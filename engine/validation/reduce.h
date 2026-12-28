// Shrinks a failing case to one that a person can read.
#pragma once

#include <functional>
#include <string>

namespace trawl::validation {

// Removes ever smaller pieces of `input` for as long as `still_fails` holds.
// Gives up after `max_tries` calls and returns the best so far.
std::string Reduce(std::string input, const std::function<bool(const std::string&)>& still_fails, int max_tries);

}  // namespace trawl::validation
