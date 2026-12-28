// Checks a pattern on text made to mislead the shortcuts that its plan allows.
//
// A corpus rarely has many lines that look like a match to a finder but are
// none. Here nearly every line does. That tests the claim that what fits is a
// match, where a plan makes it, and it makes LineMatcher give up on a finder
// halfway through the text.
#pragma once

#include <cstdint>
#include <optional>
#include <string_view>
#include <vector>

#include "check.h"
#include "core/planner.h"
#include "core/searcher.h"
#include "re2/re2.h"

namespace trawl::validation {

struct MadeTextResult {
  std::optional<Disagreement> wrong_answer;  // LineMatcher finds other lines than `re`
  std::optional<Disagreement> wrong_plan;    // something fits, but is no match
  // So many lines had what the plan asks for, yet no match, that looking for
  // it cannot have been worth it.
  bool many_misses = false;
};

// `re` defines what the right lines are. `matching` are lines that match, to be
// strewn in; there may be none.
MadeTextResult CheckOnMadeText(const Plan& plan, const SearchOptions& options, const RE2& re,
                               const std::vector<std::string_view>& matching);

}  // namespace trawl::validation
