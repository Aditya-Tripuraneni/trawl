#include "limited.h"

#include <algorithm>
#include <functional>
#include <string_view>
#include <thread>
#include <utility>
#include <vector>

#include "absl/strings/str_cat.h"

namespace trawl::validation {
namespace {

// Small, so that there is nearly always something to leave out.
constexpr uint32_t kFiles = 3;
constexpr uint32_t kLines = 2;

// Runs every task at once in a thread of its own.
class Threads {
 public:
  ~Threads() {
    for (std::thread& t : threads_) t.join();
  }
  bool Run(std::function<void()> task) {
    threads_.emplace_back(std::move(task));
    return true;
  }

 private:
  std::vector<std::thread> threads_;  // only the thread that searches adds any
};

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
  Threads threads;
  const auto limited =
      Search(segment, options, {}, [&](std::function<void()> task) { return threads.Run(std::move(task)); });
  const auto complain = [](uint32_t doc, std::string_view what) {
    return Disagreement{.what = absl::StrCat("with limits and threads: ", what), .doc = doc, .line = 0, .text = ""};
  };
  if (!limited.ok()) return complain(0, limited.status().ToString());
  if (limited->incomplete) return std::nullopt;  // out of time, and it says so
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
