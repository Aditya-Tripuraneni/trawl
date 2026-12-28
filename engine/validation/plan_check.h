// Holds a plan against text: does it admit what the pattern matches, and is
// what it claims to be a match one?
#pragma once

#include <string_view>

#include "core/planner.h"

namespace trawl::validation {

// Whether a line consisting of just `text` could be found with the plan: it
// must satisfy the trigram query and contain a required literal and window. If
// not, although the pattern matches all of `text`, the plan is wrong.
bool PlanAdmits(const Plan& plan, std::string_view text);

// Whether some bytes of `text` fit the window. Every text fits an empty one.
bool FitsSomewhere(const Window& window, std::string_view text);

// Whether `text` has one of the characters outside ASCII that RE2 takes for
// ASCII letters when ignoring case. Plans do not apply to such text.
bool HasExoticLetter(std::string_view text);

}  // namespace trawl::validation
