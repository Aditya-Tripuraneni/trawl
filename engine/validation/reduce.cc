#include "reduce.h"

#include <algorithm>
#include <utility>

namespace trawl::validation {

std::string Reduce(std::string input, const std::function<bool(const std::string&)>& still_fails, int max_tries) {
  int tries = 0;
  for (size_t piece = std::max<size_t>(input.size() / 2, 1);;) {
    bool shrunk = false;
    for (size_t at = 0; at < input.size();) {
      if (++tries > max_tries) return input;
      std::string shorter = input;
      shorter.erase(at, piece);
      if (still_fails(shorter)) {
        input = std::move(shorter);
        shrunk = true;
      } else {
        at += piece;
      }
    }
    // At a single byte, go round again: one removal can make another possible.
    if (piece > 1) {
      piece /= 2;
    } else if (!shrunk) {
      return input;
    }
  }
}

}  // namespace trawl::validation
