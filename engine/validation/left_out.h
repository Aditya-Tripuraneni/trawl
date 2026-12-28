// Which lines the engine may leave out of an answer that it marks as incomplete.
//
// RE2 cannot be interrupted, so the engine never gives it more than
// kMaxRegexWork at once, and searches a line that is longer in overlapping
// pieces. It promises to miss no match of up to half a piece, and none at all if
// the pattern limits the length of a match to that. This decides which lines are
// excused, without asking the engine's own code.
#pragma once

#include <cstddef>
#include <string_view>

#include "check.h"
#include "re2/re2.h"

namespace trawl::validation {

// Whether the pattern has a repetition without an upper limit: "*", "+" or
// "{n,}". If not, no match is longer than the compiled pattern, because an
// instruction reads at most one byte and none can run twice.
bool RepeatsWithoutLimit(std::string_view pattern);

class LeftOutRule {
 public:
  // `re` is the plain RE2 for `query`, and has to outlive this.
  LeftOutRule(const Query& query, const RE2& re);

  bool MayLeaveOut(std::string_view line) const;

  size_t program() const { return program_; }  // size of the compiled pattern
  size_t piece() const { return piece_; }      // longest line that is searched in one go

 private:
  bool HasShortMatch(std::string_view line) const;

  const RE2& re_;
  const size_t program_;
  const size_t piece_;
  const bool all_matches_fit_;
};

}  // namespace trawl::validation
