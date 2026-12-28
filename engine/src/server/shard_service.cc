#include "server/shard_service.h"

#include <algorithm>
#include <filesystem>
#include <system_error>
#include <thread>
#include <utility>

#include "absl/random/random.h"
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
        v1::Range* range = l->add_ranges();
        range->set_begin(r.begin);
        range->set_end(r.end);
      }
    }
  }
  v1::SearchStats* stats = response->mutable_stats();
  stats->set_files_matched(result.files_matched);
  stats->set_lines_matched(result.lines_matched);
  stats->set_files_scanned(result.files_scanned);
  stats->set_files_total(files_total);
  response->set_incomplete(result.incomplete);
}

grpc::Status ToGrpc(const absl::Status& status) {
  // The two sets of codes have the same values.
  return {static_cast<grpc::StatusCode>(status.code()), std::string(status.message())};
}

}  // namespace

absl::StatusOr<LoadedSegment> LoadSegment(const std::string& path) {
  std::error_code error;
  const std::filesystem::path resolved = std::filesystem::canonical(path, error);
  if (error) return absl::NotFoundError(absl::StrCat(path, ": ", error.message()));
  auto segment = Segment::Open(resolved.string());
  if (!segment.ok()) return segment.status();
  return LoadedSegment{.segment = *std::move(segment),
                       .generation = resolved.parent_path().filename().string()};
}

ShardServiceImpl::ShardServiceImpl(LoadedSegment segment, const ShardOptions& options)
    : options_(options), current_(std::move(segment)), pool_(options.workers, options.max_queued) {}

void ShardServiceImpl::Swap(LoadedSegment segment) {
  {
    const std::lock_guard lock(mutex_);
    std::swap(current_, segment);
  }
  // The old segment is released here, outside the lock: unmapping can be slow.
}

LoadedSegment ShardServiceImpl::Current() const {
  const std::lock_guard lock(mutex_);
  return current_;
}

grpc::ServerUnaryReactor* ShardServiceImpl::Search(grpc::CallbackServerContext* context,
                                                   const v1::SearchRequest* request,
                                                   v1::SearchResponse* response) {
  grpc::ServerUnaryReactor* reactor = context->DefaultReactor();
  const bool accepted = pool_.TrySubmit([this, context, request, response, reactor, received = Clock::now()] {
    reactor->Finish(RunSearch(context, *request, received, response));
  });
  if (!accepted) reactor->Finish({grpc::StatusCode::RESOURCE_EXHAUSTED, "too many searches are waiting"});
  return reactor;
}

grpc::Status ShardServiceImpl::RunSearch(grpc::CallbackServerContext* context, const v1::SearchRequest& request,
                                         Clock::time_point received, v1::SearchResponse* response) const {
  // The caller may have given up, or found an answer elsewhere, while this
  // search was queued.
  if (context->IsCancelled()) return grpc::Status::CANCELLED;
  MaybeDelay(*context);

  const LoadedSegment current = Current();
  const auto start = Clock::now();
  auto result = trawl::Search(*current.segment, ToOptions(request, received),
                              [context] { return context->IsCancelled(); });
  if (!result.ok()) return ToGrpc(result.status());
  FillResponse(*std::move(result), current.segment->doc_count(), response);
  response->set_generation(current.generation);
  response->mutable_stats()->set_engine_micros(static_cast<uint64_t>(
      std::chrono::duration_cast<std::chrono::microseconds>(Clock::now() - start).count()));
  return grpc::Status::OK;
}

void ShardServiceImpl::MaybeDelay(const grpc::CallbackServerContext& context) const {
  if (options_.inject_delay.count() == 0) return;
  thread_local absl::BitGen random;
  if (!absl::Bernoulli(random, options_.inject_delay_fraction)) return;
  // In small steps, so that a cancelled search frees its thread.
  const auto until = Clock::now() + options_.inject_delay;
  while (Clock::now() < until && !context.IsCancelled()) {
    std::this_thread::sleep_for(std::chrono::milliseconds(1));
  }
}

grpc::ServerUnaryReactor* ShardServiceImpl::Info(grpc::CallbackServerContext* context, const v1::InfoRequest*,
                                                 v1::InfoResponse* response) {
  const LoadedSegment current = Current();
  const SegmentStats stats = current.segment->stats();
  response->set_generation(current.generation);
  response->set_files(stats.doc_count);
  response->set_content_bytes(stats.content_bytes);
  response->set_index_bytes(stats.index_bytes());
  response->set_trigrams(stats.trigram_count);
  grpc::ServerUnaryReactor* reactor = context->DefaultReactor();
  reactor->Finish(grpc::Status::OK);
  return reactor;
}

}  // namespace trawl
