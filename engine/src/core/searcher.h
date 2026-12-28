// Searches one segment, all at once or in parts.
#pragma once

#include <chrono>
#include <cstdint>
#include <functional>
#include <memory>
#include <optional>
#include <string>
#include <vector>

#include "absl/status/statusor.h"
#include "core/segment.h"

namespace trawl {

struct SearchOptions {
  std::string pattern;  // RE2 syntax, matched against one line at a time
  bool literal = false;
  bool ignore_case = false;
  std::string repo_filter;  // RE2; empty means every repository
  std::string path_filter;
  uint32_t max_files = 50;
  uint32_t max_lines_per_file = 10;
  // Return what was found so far at this time, marked incomplete.
  std::optional<std::chrono::steady_clock::time_point> stop_at;
};

struct ByteRange {
  uint32_t begin;
  uint32_t end;
  bool operator==(const ByteRange&) const = default;
};

struct LineMatch {
  uint32_t number;  // from 1
  std::string text;
  std::vector<ByteRange> ranges;
  bool truncated;
};

struct FileMatch {
  uint32_t doc;
  std::string repo;
  std::string path;
  uint32_t matching_lines;
  double score;
  std::vector<LineMatch> lines;
};

// What it took to find the matching lines, not counting what it took to show
// them. Always the same for the same search, unless it is stopped.
struct SearchWork {
  uint64_t chunks_scanned = 0;
  uint64_t bytes_scanned = 0;
  uint64_t regex_calls = 0;
  uint64_t regex_bytes = 0;  // of those scanned, how many RE2 had to look at
};

struct SearchResult {
  std::vector<FileMatch> files;  // best first
  uint64_t files_matched = 0;
  uint64_t lines_matched = 0;
  uint64_t files_scanned = 0;
  SearchWork work;
  // Something may be missing: time ran out, or a line was left out because it
  // is too long to be searched for so complex a pattern (see matcher.h).
  bool incomplete = false;
};

inline constexpr size_t kMaxPatternBytes = 4096;
// RE2 cannot be interrupted, and with some patterns it needs a nanosecond or
// more for each byte of text and each instruction of the compiled pattern. To
// keep time limits, it is never given more than this many bytes times
// instructions at once: a tenth of a second, or about a second at worst. Longer
// lines it gets in pieces.
inline constexpr size_t kMaxRegexWork = size_t{1} << 27;
// Patterns with more instructions could not even search one chunk, and are
// refused. Very few are that large, such as "[\\pL\\pN]{100}".
inline constexpr size_t kMaxProgramSize = kMaxRegexWork / kChunkBytes;
inline constexpr size_t kMaxLineBytes = 512;
inline constexpr size_t kMaxRangesPerLine = 64;
// Once a response has about this size, counted as the memory it takes up in the
// query server, the remaining files come back without their lines. The last file
// with lines can add another megabyte or two, and the names of the rest come on top.
inline constexpr size_t kMaxRenderedBytes = size_t{2} << 20;

// A search that knows what it has to read but has not read it yet. The reading
// is divided into parts of about a megabyte, or more if one file is larger.
// A server can take turns between the parts of several searches, and share out
// those of one among its threads. None of that changes the answer.
class PreparedSearch {
 public:
  virtual ~PreparedSearch() = default;

  // How many parts there are. None if the index rules out every file.
  virtual size_t parts() const = 0;

  // Searches one part. Different parts can be searched at the same time.
  // Returns false once the search is cancelled or out of time; the parts that
  // have not begun by then can be left out.
  virtual bool SearchPart(size_t i) = 0;

  // The answer. Call it once, when no part is being searched any more.
  virtual absl::StatusOr<SearchResult> Finish() = 0;
};

// Returns INVALID_ARGUMENT for a bad pattern. The segment has to outlive the
// search. `cancelled` is asked before every chunk and every range, by all threads
// that take part, so it should take no lock. Once it returns true, it is not
// asked again, and Finish() returns CANCELLED.
absl::StatusOr<std::unique_ptr<PreparedSearch>> Prepare(const Segment& segment, const SearchOptions& options,
                                                        std::function<bool()> cancelled = {});

// Does the whole search on this thread. Totals always cover every match,
// however few files are returned.
absl::StatusOr<SearchResult> Search(const Segment& segment, const SearchOptions& options,
                                    std::function<bool()> cancelled = {});

}  // namespace trawl
