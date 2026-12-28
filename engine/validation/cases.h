// Reads the patterns to validate.
#pragma once

#include <string>
#include <vector>

#include "absl/status/statusor.h"

namespace trawl::validation {

struct Case {
  std::string pattern;
  // Texts made from the pattern, most of which it matches (see
  // bench/datasets/matchgen). May be empty.
  std::vector<std::string> texts;
};

// One JSON value per line: either a string, which is a pattern, or an array of
// strings, which is a pattern followed by its texts.
absl::StatusOr<std::vector<Case>> ReadCases(const std::string& path);

}  // namespace trawl::validation
