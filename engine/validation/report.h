// Collects outcomes from many threads.
#pragma once

#include <array>
#include <cstdint>
#include <cstdio>
#include <mutex>
#include <set>
#include <string>
#include <utility>

#include "check.h"

namespace trawl::validation {

enum Mode : size_t { kRegex, kRegexIgnoringCase, kLiteral, kLiteralIgnoringCase, kModeCount };

Query MakeQuery(const std::string& pattern, Mode mode);

class Report {
 public:
  // Failures are written to `failures` as they are found, and so is what could
  // not be compared for lack of time.
  // Queries whose answer lacks lines too long for the pattern go to
  // `left_out`, one per line, unless that is null.
  Report(std::FILE* failures, std::FILE* left_out) : failures_(failures), left_out_(left_out) {}

  void Add(const Query& query, Mode mode, const Outcome& outcome);
  // Prints one line per mode as JSON.
  void Print(std::FILE* out) const;
  // Prints the shortest of the patterns whose answers lack lines. Those are the
  // ones that somebody could type, and a total does not show them.
  void PrintLeftOut(std::FILE* out) const;

  uint64_t failures() const;

 private:
  struct Counts {
    uint64_t total = 0;
    uint64_t rejected = 0;
    uint64_t too_long = 0;
    uint64_t too_complex = 0;
    uint64_t scan_timeouts = 0;
    uint64_t engine_timeouts = 0;
    uint64_t skipped_lines = 0;
    uint64_t compared = 0;
    uint64_t matched = 0;
    uint64_t narrowed = 0;
    uint64_t with_window = 0;
    uint64_t window_is_match = 0;
    uint64_t many_misses = 0;
    uint64_t lines_matched = 0;
    uint64_t matches_checked = 0;
    uint64_t wrong_answers = 0;
    uint64_t wrong_plans = 0;
  };

  void Describe(const Query& query, const char* kind, const Disagreement& d);

  std::FILE* const failures_;
  std::FILE* const left_out_;
  mutable std::mutex mu_;
  std::array<Counts, kModeCount> counts_;
  std::set<std::pair<size_t, std::string>> shortest_left_out_;  // by length
};

}  // namespace trawl::validation
