#include "limited.h"

#include <algorithm>
#include <atomic>
#include <chrono>
#include <string_view>
#include <thread>
#include <vector>

#include "absl/status/statusor.h"
#include "absl/strings/str_cat.h"

namespace trawl::validation {
namespace {

// Small, so that there is nearly always something to leave out.
constexpr uint32_t kFiles = 3;
constexpr uint32_t kLines = 2;

// Shares the work among more threads than there are cores, so that parts end in
// another order than they began.
constexpr size_t kThreads = 32;

absl::StatusOr<SearchResult> SearchWithThreads(const Segment& segment, const SearchOptions& options) {
  const auto search = Prepare(segment, options);
  if (!search.ok()) return search.status();
  const size_t parts = (*search)->parts();
  std::atomic<size_t> next = 0;
  std::vector<std::thread> threads;
  for (size_t t = 0; t < std::min(parts, kThreads); ++t) {
    threads.emplace_back([&] {
      for (size_t i; (i = next.fetch_add(1)) < parts;) {
        if (!(*search)->SearchPart(i)) return;
      }
    });
  }
  for (std::thread& t : threads) t.join();
  return (*search)->Finish();
}

bool SameLine(const LineMatch& a, const LineMatch& b) {
  return a.number == b.number && a.text == b.text && a.ranges == b.ranges && a.truncated == b.truncated;
}

std::string_view Difference(const FileMatch& got, const FileMatch& want) {
  if (got.doc != want.doc || got.repo != want.repo || got.path != want.path) return "another file";
  if (got.score != want.score) return "another score";
  if (got.matching_lines != want.matching_lines) return "another number of matching lines";
  // The full answer leaves out lines once it is large.
  if (want.lines.size() < want.matching_lines) return "";
  if (got.lines.size() != std::min<size_t>(kLines, want.lines.size())) return "the wrong number of lines";
  if (!std::equal(got.lines.begin(), got.lines.end(), want.lines.begin(), SameLine)) return "another line";
  return "";
}

}  // namespace

std::optional<Disagreement> CompareLimited(const Segment& segment, SearchOptions options, const SearchResult& full) {
  options.max_files = kFiles;
  options.max_lines_per_file = kLines;
  const auto limited = SearchWithThreads(segment, options);
  const auto complain = [](uint32_t doc, std::string_view what) {
    return Disagreement{.what = absl::StrCat("with limits and threads: ", what), .doc = doc, .line = 0, .text = ""};
  };
  if (!limited.ok()) return complain(0, limited.status().ToString());
  if (limited->incomplete && options.stop_at && std::chrono::steady_clock::now() >= *options.stop_at) {
    return std::nullopt;  // out of time, and it says so
  }
  if (limited->incomplete != full.incomplete) {
    return complain(0, limited->incomplete ? "incomplete for no reason" : "it does not say that lines are missing");
  }
  if (limited->files_matched != full.files_matched || limited->lines_matched != full.lines_matched ||
      limited->files_scanned != full.files_scanned) {
    return complain(0, absl::StrCat("other totals: ", limited->files_matched, " files, ", limited->lines_matched,
                                    " lines, ", limited->files_scanned, " scanned, instead of ", full.files_matched,
                                    ", ", full.lines_matched, ", ", full.files_scanned));
  }
  if (limited->files.size() != std::min<size_t>(kFiles, full.files.size()))
    return complain(0, "the wrong number of files");
  for (size_t i = 0; i < limited->files.size(); ++i) {
    const auto difference = Difference(limited->files[i], full.files[i]);
    if (!difference.empty()) return complain(full.files[i].doc, difference);
  }
  return std::nullopt;
}

}  // namespace trawl::validation
