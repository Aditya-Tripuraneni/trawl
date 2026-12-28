#pragma once

#include <cstdint>
#include <string_view>

#include "core/matcher.h"
#include "core/segment.h"

namespace trawl {

// Scores one file from its matching lines.
//
// The score is a sum whose parts are easy to explain: a line that seems to
// define what was searched for beats a match in the file's name, which beats a
// match of a whole word. Shorter paths win ties.
class Ranker {
 public:
  explicit Ranker(const LineMatcher& matcher) : matcher_(matcher) {}

  // Takes in a matching line. Cheap once enough lines have been seen.
  void See(std::string_view line);
  double Score(const DocView& doc) const;

 private:
  const LineMatcher& matcher_;
  uint32_t lines_seen_ = 0;
  bool whole_word_ = false;
  bool definition_ = false;
};

}  // namespace trawl
