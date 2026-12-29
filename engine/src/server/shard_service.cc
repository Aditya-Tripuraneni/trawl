#include "server/shard_service.h"

#include <algorithm>
#include <atomic>
#include <string>
#include <string_view>
#include <thread>
#include <utility>

#include "absl/random/random.h"
#include "absl/strings/escaping.h"
#include "absl/strings/str_cat.h"
#include "core/searcher.h"

namespace trawl {
namespace {

using Clock = std::chrono::steady_clock;

constexpr uint32_t kDefaultMaxFiles = 50;
constexpr uint32_t kDefaultMaxLines = 10;
constexpr uint32_t kMaxFilesOrLines = 1000;

uint32_t LimitOr(uint32_t requested, uint32_t default_value) {
  return requested == 0 ? default_value : std::min(requested, kMaxFilesOrLines);
}

SearchOptions ToOptions(const v1::SearchRequest& request, Clock::time_point received) {
  SearchOptions options{
      .pattern = request.pattern(),
      .literal = request.literal(),
      .ignore_case = request.case_insensitive(),
      .repo_filter = request.repo_filter(),
      .path_filter = request.path_filter(),
      .max_files = LimitOr(request.max_files(), kDefaultMaxFiles),
      .max_lines_per_file = LimitOr(request.max_lines_per_file(), kDefaultMaxLines),
      .stop_at = std::nullopt,
  };
  if (request.time_budget_ms() != 0) {
    // Counted from arrival, so time spent queueing is part of the budget.
    options.stop_at = received + std::chrono::milliseconds(request.time_budget_ms());
  }
  return options;
}

void FillResponse(SearchResult result, uint64_t files_total, v1::SearchResponse* response) {
  for (FileMatch& file : result.files) {
    v1::FileMatch* out = response->add_files();
    out->set_repo(std::move(file.repo));
    out->set_path(std::move(file.path));
    out->set_matching_lines(file.matching_lines);
    out->set_score(file.score);
    for (LineMatch& line : file.lines) {
      v1::LineMatch* l = out->add_lines();
      l->set_line_number(line.number);
      l->set_text(std::move(line.text));
      l->set_truncated(line.truncated);
      for (const ByteRange& r : line.ranges) {
        l->add_match_offsets(r.begin);
        l->add_match_offsets(r.end);
      }
    }
  }
  v1::SearchStats* stats = response->mutable_stats();
  stats->set_files_matched(result.files_matched);
  stats->set_lines_matched(result.lines_matched);
  stats->set_files_scanned(result.files_scanned);
  stats->set_chunks_scanned(result.work.chunks_scanned);
  stats->set_bytes_scanned(result.work.bytes_scanned);
  stats->set_regex_calls(result.work.regex_calls);
  stats->set_regex_bytes(result.work.regex_bytes);
  stats->set_files_total(files_total);
  response->set_incomplete(result.incomplete);
}

// Both kinds of response say which part of which index they are about.
template <typename Response>
void FillIdentity(const SegmentIdentity& identity, Response* response) {
  response->set_generation(identity.generation);
  response->set_shard(identity.shard);
  response->set_shard_count(identity.shard_count);
}

grpc::Status ToGrpc(const absl::Status& status) {
  // The two sets of codes have the same values.
  return {static_cast<grpc::StatusCode>(status.code()), std::string(status.message())};
}

// A call that is being answered. gRPC says here when nobody waits for the answer
// any more: the caller has cancelled or gone, its deadline has passed, or the
// server is shutting down. The context knows that too, but takes a lock to say
// it, and all threads of a search ask before every chunk.
class SearchCall final : public grpc::ServerUnaryReactor {
 public:
  bool cancelled() const { return cancelled_; }

 private:
  void OnCancel() override { cancelled_ = true; }
  void OnDone() override { delete this; }

  std::atomic<bool> cancelled_ = false;
};

// One search, which answers the caller at the end.
class SearchJob final : public Job {
 public:
  // The pointers are valid until call->Finish().
  SearchJob(std::shared_ptr<const Segment> segment, std::chrono::milliseconds delay, const v1::SearchRequest& request,
            v1::SearchResponse* response, SearchCall* call)
      : segment_(std::move(segment)),
        delay_(delay),
        options_(ToOptions(request, Clock::now())),
        response_(response),
        call_(call) {}

  size_t Start() override {
    Delay();
    // The caller may have given up, or found an answer elsewhere, in the
    // meantime.
    if (call_->cancelled()) {
      status_ = grpc::Status::CANCELLED;
      return 0;
    }
    const auto start = Clock::now();
    auto search = Prepare(*segment_, options_, [this] { return call_->cancelled(); });
    if (!search.ok()) {
      status_ = ToGrpc(search.status());
      return 0;
    }
    search_ = *std::move(search);
    AddTimeSince(start);
    return search_->parts();
  }

  bool Step(size_t i) override {
    const auto start = Clock::now();
    const bool go_on = search_->SearchPart(i);
    AddTimeSince(start);
    return go_on;
  }

  void Finish() override {
    if (search_) status_ = Answer();
    call_->Finish(status_);
  }

  bool Stopped() const override {
    return call_->cancelled() || (options_.stop_at && Clock::now() >= *options_.stop_at);
  }

 private:
  void Delay() const {
    // In small steps, so that a cancelled search frees its thread.
    const auto until = Clock::now() + delay_;
    while (Clock::now() < until && !call_->cancelled()) {
      std::this_thread::sleep_for(std::chrono::milliseconds(1));
    }
  }

  void AddTimeSince(Clock::time_point start) { time_spent_ += (Clock::now() - start).count(); }

  grpc::Status Answer() {
    const auto start = Clock::now();
    auto result = search_->Finish();
    if (!result.ok()) return ToGrpc(result.status());
    FillResponse(*std::move(result), segment_->doc_count(), response_);
    FillIdentity(segment_->identity(), response_);
    AddTimeSince(start);
    response_->mutable_stats()->set_engine_micros(static_cast<uint64_t>(
        std::chrono::duration_cast<std::chrono::microseconds>(Clock::duration(time_spent_)).count()));
    return grpc::Status::OK;
  }

  const std::shared_ptr<const Segment> segment_;
  const std::chrono::milliseconds delay_;
  const SearchOptions options_;
  v1::SearchResponse* const response_;
  SearchCall* const call_;
  std::unique_ptr<PreparedSearch> search_;
  std::atomic<Clock::rep> time_spent_ = 0;  // by all threads together
  grpc::Status status_;
};

}  // namespace

ShardServiceImpl::ShardServiceImpl(std::shared_ptr<const Segment> segment, const ShardOptions& options)
    : options_(options),
      current_(std::move(segment)),
      pool_({.for_any_job = options.workers, .for_small_jobs = 1}, options.max_queued) {}

absl::Status ShardServiceImpl::Swap(std::shared_ptr<const Segment> next) {
  {
    const std::lock_guard lock(mutex_);
    if (auto s = CheckSamePart(*next); !s.ok()) return s;
    std::swap(current_, next);
    if (next->identity().generation != current_->identity().generation) std::swap(previous_, next);
  }
  // What nobody can ask for any more is released here, outside the lock:
  // unmapping can be slow.
  return absl::OkStatus();
}

absl::Status ShardServiceImpl::AddPrevious(std::shared_ptr<const Segment> previous) {
  const std::lock_guard lock(mutex_);
  if (auto s = CheckSamePart(*previous); !s.ok()) return s;
  if (previous->identity().generation != current_->identity().generation) previous_ = std::move(previous);
  return absl::OkStatus();
}

absl::Status ShardServiceImpl::CheckSamePart(const Segment& other) const {
  const SegmentIdentity& have = current_->identity();
  const SegmentIdentity& id = other.identity();
  if (id.shard == have.shard && id.shard_count == have.shard_count) return absl::OkStatus();
  return absl::FailedPreconditionError(absl::StrCat("this server has shard ", have.shard, " of ", have.shard_count,
                                                    ", but the segment is shard ", id.shard, " of ", id.shard_count));
}

std::shared_ptr<const Segment> ShardServiceImpl::Find(const v1::SearchRequest& request) const {
  const std::lock_guard lock(mutex_);
  if (!request.has_generation() || request.generation() == current_->identity().generation) return current_;
  if (previous_ != nullptr && request.generation() == previous_->identity().generation) return previous_;
  return nullptr;
}

grpc::ServerUnaryReactor* ShardServiceImpl::Search(grpc::CallbackServerContext*, const v1::SearchRequest* request,
                                                   v1::SearchResponse* response) {
  auto* const call = new SearchCall;  // deletes itself
  std::shared_ptr<const Segment> segment = Find(*request);
  if (segment == nullptr) {
    const std::string_view name = std::string_view(request->generation()).substr(0, 64);  // may be anything
    call->Finish(
        {grpc::StatusCode::NOT_FOUND, absl::StrCat("there is no generation \"", absl::CEscape(name), "\" here")});
    return call;
  }
  const bool accepted =
      pool_.TrySubmit(std::make_unique<SearchJob>(std::move(segment), PickDelay(), *request, response, call));
  if (!accepted) call->Finish({grpc::StatusCode::RESOURCE_EXHAUSTED, "too many searches are waiting"});
  return call;
}

// How long to hold up the next search.
std::chrono::milliseconds ShardServiceImpl::PickDelay() const {
  if (options_.inject_delay.count() == 0) return {};
  thread_local absl::BitGen random;
  return absl::Bernoulli(random, options_.inject_delay_fraction) ? options_.inject_delay : std::chrono::milliseconds{};
}

grpc::ServerUnaryReactor* ShardServiceImpl::Info(grpc::CallbackServerContext* context, const v1::InfoRequest*,
                                                 v1::InfoResponse* response) {
  std::shared_ptr<const Segment> segment, previous;
  {
    const std::lock_guard lock(mutex_);
    segment = current_;
    previous = previous_;
  }
  response->add_generations(segment->identity().generation);
  if (previous != nullptr) response->add_generations(previous->identity().generation);
  const SegmentStats stats = segment->stats();
  FillIdentity(segment->identity(), response);
  response->set_files(stats.doc_count);
  response->set_content_bytes(stats.content_bytes);
  response->set_index_bytes(stats.index_bytes());
  response->set_trigrams(stats.trigram_count);
  grpc::ServerUnaryReactor* reactor = context->DefaultReactor();
  reactor->Finish(grpc::Status::OK);
  return reactor;
}

}  // namespace trawl
