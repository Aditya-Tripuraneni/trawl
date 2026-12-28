// Runs one search over one segment.
#pragma once

#include <chrono>
#include <cstdint>
#include <functional>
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

struct SearchResult {
  std::vector<FileMatch> files;  // best first
  uint64_t files_matched = 0;
  uint64_t lines_matched = 0;
  uint64_t files_scanned = 0;
  bool incomplete = false;
};

inline constexpr size_t kMaxPatternBytes = 4096;
inline constexpr size_t kMaxLineBytes = 512;
inline constexpr size_t kMaxRangesPerLine = 64;
// Once this much has been collected for the caller, the remaining files come
// back without their lines. The last file with lines can add another megabyte,
// and the names of the rest come on top.
inline constexpr size_t kMaxRenderedBytes = size_t{2} << 20;

// Runs a task on another thread if one is free right now; otherwise returns
// false and drops the task.
using Spawn = std::function<bool(std::function<void()>)>;

// Totals always cover every match, however few files are returned. Returns
// INVALID_ARGUMENT for a bad pattern and CANCELLED once `cancelled` returns
// true. It is asked often, and by several threads if `spawn` is given, which
// lets a search that has a lot to read share the work out. The answer is the
// same either way.
absl::StatusOr<SearchResult> Search(const Segment& segment, const SearchOptions& options,
                                    const std::function<bool()>& cancelled = {}, const Spawn& spawn = {});

}  // namespace trawl
