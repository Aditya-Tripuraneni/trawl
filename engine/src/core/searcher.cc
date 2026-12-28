#include "core/searcher.h"

#include <algorithm>
#include <atomic>
#include <iterator>
#include <memory>
#include <mutex>
#include <string_view>
#include <tuple>
#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"
#include "core/matcher.h"
#include "core/ranker.h"
#include "core/trigram_query.h"
#include "re2/re2.h"

namespace trawl {
namespace {

// How much one thread takes on at a time. Small searches are a single part.
constexpr size_t kChunksPerPart = 128;
// How often to ask whether the search was cancelled. The answer may be behind a
// lock that all threads of a search contend for, unlike the time.
constexpr size_t kChunksPerCancelCheck = 16;

absl::StatusOr<std::unique_ptr<RE2>> CompileFilter(std::string_view name, const std::string& pattern) {
  if (pattern.empty()) return nullptr;
  if (pattern.size() > kMaxPatternBytes) {
    return absl::InvalidArgumentError(absl::StrCat("the ", name, " filter is over ", kMaxPatternBytes, " bytes"));
  }
  auto re = std::make_unique<RE2>(pattern, RE2::Quiet);
  if (!re->ok()) return absl::InvalidArgumentError(absl::StrCat("bad ", name, " filter: ", re->error()));
  if (static_cast<size_t>(re->ProgramSize()) > kMaxProgramSize) {
    return absl::InvalidArgumentError(absl::StrCat("the ", name, " filter is too complex"));
  }
  return re;
}

// Decides which files a search covers at all.
class FileFilter {
 public:
  static absl::StatusOr<FileFilter> Create(const SearchOptions& options) {
    auto repo = CompileFilter("repository", options.repo_filter);
    if (!repo.ok()) return repo.status();
    auto path = CompileFilter("file", options.path_filter);
    if (!path.ok()) return path.status();
    return FileFilter(*std::move(repo), *std::move(path));
  }

  bool Accepts(const DocView& doc) {
    if (repo_ && doc.repo.data() != last_repo_.data()) {
      // Files of one repository share its name's storage, so this runs rarely.
      last_repo_ = doc.repo;
      last_repo_accepted_ = RE2::PartialMatch(doc.repo, *repo_);
    }
    return last_repo_accepted_ && (!path_ || RE2::PartialMatch(doc.path, *path_));
  }

 private:
  FileFilter(std::unique_ptr<RE2> repo, std::unique_ptr<RE2> path) : repo_(std::move(repo)), path_(std::move(path)) {}

  std::unique_ptr<RE2> repo_;
  std::unique_ptr<RE2> path_;
  std::string_view last_repo_;
  bool last_repo_accepted_ = true;
};

// The chunks that have to be searched.
class ChunkList {
 public:
  ChunkList(const Segment& segment, Candidates candidates)
      : all_(candidates.all),
        count_(all_ ? segment.chunk_count() : candidates.chunks.size()),
        chunks_(std::move(candidates.chunks)) {}

  size_t size() const { return count_; }
  uint32_t operator[](size_t i) const { return all_ ? static_cast<uint32_t>(i) : chunks_[i]; }

 private:
  bool all_;
  size_t count_;
  std::vector<uint32_t> chunks_;
};

struct Hit {
  uint32_t doc;
  uint32_t lines;
  double score;
  size_t first_chunk;  // the file's part of the ChunkList
  size_t last_chunk;   // one past the end
};

// The longest prefix of at most `limit` bytes that does not split a character.
size_t CutPoint(std::string_view s, size_t limit) {
  if (s.size() <= limit) return s.size();
  size_t cut = limit;
  while (cut > limit - 4 && (static_cast<unsigned char>(s[cut]) & 0xC0) == 0x80) --cut;
  return (static_cast<unsigned char>(s[cut]) & 0xC0) == 0x80 ? limit : cut;
}

// Roughly the memory that a file of a response takes up in the query server,
// which keeps an object for every line and turns the ranges into text. For short
// lines with many matches that is far more than the lines themselves.
constexpr size_t kLineObjectBytes = 128;
constexpr size_t kRangeObjectBytes = 16;

size_t RenderedBytes(const FileMatch& file) {
  size_t bytes = file.repo.size() + file.path.size() + 32;
  for (const LineMatch& line : file.lines) {
    bytes += line.text.size() + kRangeObjectBytes * line.ranges.size() + kLineObjectBytes;
  }
  return bytes;
}

// The query server treats searches for up to 1000 lines as ordinary ones. Even if
// every line is as large as it can be, that leaves 400 bytes for each file's name.
static_assert(1000 * (kMaxLineBytes + kRangeObjectBytes * kMaxRangesPerLine + kLineObjectBytes) < kMaxRenderedBytes);

// What one thread needs to search chunks.
struct Worker {
  std::shared_ptr<const LineMatcher> matcher;
  FileFilter filter;
};

class Searcher final : public PreparedSearch {
 public:
  Searcher(const Segment& segment, const SearchOptions& options, std::function<bool()> cancelled,
           std::shared_ptr<const LineMatcher> matcher, FileFilter filter)
      : segment_(segment),
        options_(options),
        cancelled_(std::move(cancelled)),
        matcher_(std::move(matcher)),
        chunks_(segment, FindCandidates()),
        parts_(SplitIntoParts()) {
    idle_workers_.push_back({.matcher = matcher_, .filter = std::move(filter)});
  }

  size_t parts() const override { return parts_.size(); }

  bool SearchPart(size_t i) override {
    // A filter may leave nothing to search, so the loop below might never ask.
    if (ShouldStop(0)) return false;
    Worker worker = TakeWorker();
    const bool go_on = SearchPart(parts_[i], worker);
    const std::lock_guard lock(mutex_);
    idle_workers_.push_back(std::move(worker));
    return go_on;
  }

  absl::StatusOr<SearchResult> Finish() override {
    if (was_cancelled_) return absl::CancelledError("the search was cancelled");
    result_.incomplete = out_of_time_;
    std::vector<Hit> best = TakeBestHits();
    if (auto s = Render(best); !s.ok()) return s;
    return std::move(result_);
  }

 private:
  // A run of chunks for one thread to search, and what it found there.
  struct Part {
    size_t begin;
    size_t end;
    std::vector<Hit> hits;
    uint64_t files_scanned = 0;
    uint64_t chunks_scanned = 0;
    uint64_t bytes_scanned = 0;
    uint64_t lines_matched = 0;
    MatchWork work = {};
  };

  // The chunks the index could not rule out, including those whose case
  // folding the index does not cover.
  Candidates FindCandidates() const {
    const Plan& plan = matcher_->plan();
    Candidates candidates = Evaluate(plan.query, segment_);
    const auto exotic = segment_.exotic_chunks();
    if (candidates.all || !plan.folds_case || exotic.empty()) return candidates;
    std::vector<uint32_t> merged;
    merged.reserve(candidates.chunks.size() + exotic.size());
    std::set_union(candidates.chunks.begin(), candidates.chunks.end(), exotic.begin(), exotic.end(),
                   std::back_inserter(merged));
    candidates.chunks = std::move(merged);
    return candidates;
  }

  // Never splits a file, so that each file gets one score.
  std::vector<Part> SplitIntoParts() const {
    std::vector<Part> parts;
    for (size_t begin = 0; begin < chunks_.size();) {
      size_t end = std::min(begin + kChunksPerPart, chunks_.size());
      while (end < chunks_.size() && DocOf(end) == DocOf(end - 1)) ++end;
      parts.push_back({.begin = begin, .end = end, .hits = {}});
      begin = end;
    }
    return parts;
  }

  uint32_t DocOf(size_t i) const { return segment_.chunk(chunks_[i]).doc; }

  std::string_view TextOf(size_t i) const {
    const ChunkRecord& chunk = segment_.chunk(chunks_[i]);
    return segment_.doc(chunk.doc).content.substr(chunk.begin, chunk.end - chunk.begin);
  }

  bool IsExotic(size_t i) const {
    const auto exotic = segment_.exotic_chunks();
    return std::binary_search(exotic.begin(), exotic.end(), chunks_[i]);
  }

  // Returns a worker that no other thread is using.
  Worker TakeWorker() {
    {
      const std::lock_guard lock(mutex_);
      if (!idle_workers_.empty()) {
        Worker worker = std::move(idle_workers_.back());
        idle_workers_.pop_back();
        return worker;
      }
    }
    // The filters have been compiled once already, so this cannot fail.
    return {.matcher = matcher_->Clone(), .filter = *FileFilter::Create(options_)};
  }

  // Returns false if the search should stop. What was found until then counts.
  bool SearchPart(Part& part, Worker& worker) {
    size_t searched = 0;
    for (size_t i = part.begin; i < part.end;) {
      const uint32_t id = DocOf(i);
      const DocView doc = segment_.doc(id);
      Hit hit{.doc = id, .lines = 0, .score = 0, .first_chunk = i, .last_chunk = i};
      while (hit.last_chunk < part.end && DocOf(hit.last_chunk) == id) ++hit.last_chunk;
      i = hit.last_chunk;
      if (!worker.filter.Accepts(doc)) continue;

      Ranker ranker(*worker.matcher);
      bool stopped = false;
      size_t c = hit.first_chunk;
      // Asked before every chunk, since RE2 can need milliseconds for just one.
      for (; c < hit.last_chunk && !(stopped = ShouldStop(++searched)); ++c) {
        const std::string_view text = TextOf(c);
        ++part.chunks_scanned;
        part.bytes_scanned += text.size();
        worker.matcher->ForEachLine(
            text, IsExotic(c), part.work,
            [&](size_t begin, size_t end) {
              ++hit.lines;
              ranker.See(text.substr(begin, end - begin));
              return true;
            },
            [&] { return stopped = ShouldStop(0); });
      }
      if (c > hit.first_chunk) ++part.files_scanned;
      if (hit.lines > 0) {
        hit.score = ranker.Score(doc);
        part.lines_matched += hit.lines;
        part.hits.push_back(hit);
      }
      if (stopped) return false;
    }
    return true;
  }

  bool IsLate() const { return options_.stop_at && std::chrono::steady_clock::now() >= *options_.stop_at; }

  // `searched` is how many chunks this thread has searched since it last began a
  // part.
  bool ShouldStop(size_t searched) {
    if (searched % kChunksPerCancelCheck == 0 && cancelled_ && cancelled_()) was_cancelled_ = true;
    if (IsLate()) out_of_time_ = true;
    return was_cancelled_ || out_of_time_;
  }

  // Adds up the totals and returns the files to show, best first.
  std::vector<Hit> TakeBestHits() {
    std::vector<Hit> hits;
    for (const Part& part : parts_) {
      result_.files_scanned += part.files_scanned;
      result_.files_matched += part.hits.size();
      result_.lines_matched += part.lines_matched;
      result_.work.chunks_scanned += part.chunks_scanned;
      result_.work.bytes_scanned += part.bytes_scanned;
      result_.work.regex_calls += part.work.regex_calls;
      result_.work.regex_bytes += part.work.regex_bytes;
      result_.incomplete |= part.work.skipped_lines;
      hits.insert(hits.end(), part.hits.begin(), part.hits.end());
    }
    const auto better = [&](const Hit& a, const Hit& b) {
      if (a.score != b.score) return a.score > b.score;
      const DocView x = segment_.doc(a.doc);
      const DocView y = segment_.doc(b.doc);
      return std::tie(x.repo, x.path) < std::tie(y.repo, y.path);
    };
    const size_t keep = std::min<size_t>(options_.max_files, hits.size());
    std::partial_sort(hits.begin(), hits.begin() + static_cast<ptrdiff_t>(keep), hits.end(), better);
    hits.resize(keep);
    return hits;
  }

  absl::Status Render(const std::vector<Hit>& hits) {
    result_.files.reserve(hits.size());
    size_t rendered = 0;
    for (const Hit& hit : hits) {
      if (cancelled_ && cancelled_()) return absl::CancelledError("the search was cancelled");
      // Out of time or space, a file is still worth naming.
      const bool late = !result_.files.empty() && MustHurry();
      const bool with_lines = !late && rendered < kMaxRenderedBytes;
      result_.files.push_back(RenderFile(hit, with_lines ? options_.max_lines_per_file : 0));
      rendered += RenderedBytes(result_.files.back());
    }
    return absl::OkStatus();
  }

  // Whether the time is over, in which case something will not be shown.
  bool MustHurry() {
    const bool late = IsLate();
    result_.incomplete |= late;
    return late;
  }

  // Once the time is over, returns no more than the first lines, without ranges,
  // or none if RE2 needs several calls to find the first one again.
  FileMatch RenderFile(const Hit& hit, uint32_t max_lines) {
    MatchWork work;  // the same again, so it does not count
    const DocView doc = segment_.doc(hit.doc);
    FileMatch out{.doc = hit.doc,
                  .repo = std::string(doc.repo),
                  .path = std::string(doc.path),
                  .matching_lines = hit.lines,
                  .score = hit.score,
                  .lines = {}};
    bool stopped = false;
    for (size_t i = hit.first_chunk; i < hit.last_chunk && out.lines.size() < max_lines && !stopped; ++i) {
      if (!out.lines.empty() && MustHurry()) break;
      const std::string_view text = TextOf(i);
      uint32_t number = segment_.chunk(chunks_[i]).first_line;
      size_t counted_to = 0;
      matcher_->ForEachLine(
          text, IsExotic(i), work,
          [&](size_t begin, size_t end) {
            number += static_cast<uint32_t>(std::count(text.begin() + counted_to, text.begin() + begin, '\n'));
            counted_to = begin;
            out.lines.push_back(RenderLine(text.substr(begin, end - begin), number));
            return out.lines.size() < max_lines;
          },
          [&] { return stopped = MustHurry(); });
    }
    return out;
  }

  LineMatch RenderLine(std::string_view line, uint32_t number) {
    const size_t cut = CutPoint(line, kMaxLineBytes);
    LineMatch out{
        .number = number, .text = std::string(line.substr(0, cut)), .ranges = {}, .truncated = cut < line.size()};
    // Matches are looked for a little past the cut, as one can begin before it and
    // end after it, but not to the end of a line that may be megabytes long. So
    // patterns that depend on what comes later, such as "\w+$" or "start.*end",
    // can highlight the wrong part of such a line, or nothing.
    const std::string_view searched = line.substr(0, 2 * kMaxLineBytes);
    for (size_t from = 0; out.ranges.size() < kMaxRangesPerLine;) {
      // Asked every time, since finding one match can take RE2 milliseconds.
      if (MustHurry()) break;
      const auto r = matcher_->FindInLine(searched, from);
      if (!r || r->begin >= cut) break;
      if (r->begin == r->end) {
        from = r->end + 1;
        continue;
      }
      out.ranges.push_back({r->begin, std::min(r->end, static_cast<uint32_t>(cut))});
      from = r->end;
    }
    return out;
  }

  const Segment& segment_;
  const SearchOptions options_;
  const std::function<bool()> cancelled_;
  const std::shared_ptr<const LineMatcher> matcher_;
  const ChunkList chunks_;
  std::vector<Part> parts_;
  std::mutex mutex_;
  std::vector<Worker> idle_workers_;
  std::atomic<bool> was_cancelled_ = false;
  std::atomic<bool> out_of_time_ = false;
  SearchResult result_;
};

}  // namespace

absl::StatusOr<std::unique_ptr<PreparedSearch>> Prepare(const Segment& segment, const SearchOptions& options,
                                                        std::function<bool()> cancelled) {
  auto matcher = LineMatcher::Create(options);
  if (!matcher.ok()) return matcher.status();
  auto filter = FileFilter::Create(options);
  if (!filter.ok()) return filter.status();
  return std::make_unique<Searcher>(segment, options, std::move(cancelled), *std::move(matcher), *std::move(filter));
}

absl::StatusOr<SearchResult> Search(const Segment& segment, const SearchOptions& options,
                                    std::function<bool()> cancelled) {
  auto search = Prepare(segment, options, std::move(cancelled));
  if (!search.ok()) return search.status();
  for (size_t i = 0; i < (*search)->parts(); ++i) {
    if (!(*search)->SearchPart(i)) break;
  }
  return (*search)->Finish();
}

}  // namespace trawl
