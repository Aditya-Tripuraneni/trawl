// Boolean queries over trigrams, and running them against a segment.
#pragma once

#include <cstdint>
#include <string>
#include <string_view>
#include <vector>

#include "core/segment.h"

namespace trawl {

// What a chunk's trigrams must satisfy for a line in it to possibly match.
struct TrigramQuery {
  enum class Op { kAll, kNone, kAnd, kOr };

  Op op = Op::kAll;
  std::vector<uint32_t> trigrams;  // sorted, unique
  std::vector<TrigramQuery> subs;

  static TrigramQuery All() { return {}; }
  static TrigramQuery None() { return {.op = Op::kNone, .trigrams = {}, .subs = {}}; }
  // Every trigram of `s`; All() if it is shorter than three bytes.
  static TrigramQuery ForString(std::string_view s);
  static TrigramQuery And(TrigramQuery a, TrigramQuery b);
  static TrigramQuery Or(TrigramQuery a, TrigramQuery b);

  // For tests and logs, such as "abc bcd (cde|def)".
  std::string ToString() const;
  size_t Size() const;
};

struct Candidates {
  bool all = false;              // the index could not narrow the search
  std::vector<uint32_t> chunks;  // sorted; empty if `all`
};

Candidates Evaluate(const TrigramQuery& query, const Segment& segment);

}  // namespace trawl
