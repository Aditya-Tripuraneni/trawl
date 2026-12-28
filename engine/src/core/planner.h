// Works out, from a regular expression alone, what the index can rule out.
//
// The rule that matters: a plan may be too weak, never too strong. Every
// string the pattern matches must satisfy the plan. Syntax the planner does not
// follow therefore yields the plan that rules out nothing.
//
// The analysis is the one Russ Cox described for Google Code Search: walk the
// expression keeping, for each part, either the exact set of strings it can
// match or the sets of prefixes and suffixes those strings can have, and turn
// these sets into trigrams as they grow.
//
// Everything is folded to ASCII lower case, because the index is. RE2 also
// lets "k" match U+212A and "s" match U+017F when ignoring case; plans do not
// account for that, so whoever runs a plan with `folds_case` set must scan the
// chunks in Segment::exotic_chunks() in full.
#pragma once

#include <string>
#include <string_view>
#include <vector>

#include "core/trigram_query.h"

namespace trawl {

// What must hold at one end of a literal.
enum class Edge { kNone, kWordBoundary, kLineEdge };

// Strings of which every match contains at least one.
struct RequiredLiterals {
  std::vector<std::string> any_of;  // lower case if ignore_case
  bool ignore_case = false;
  // The pattern is any_of[0] and nothing else, apart from what `before` and
  // `after` say about its ends.
  bool is_whole = false;
  Edge before = Edge::kNone;
  Edge after = Edge::kNone;

  bool empty() const { return any_of.empty(); }
  size_t ShortestLength() const;
};

struct Plan {
  TrigramQuery query;
  RequiredLiterals literals;
  bool folds_case = false;
  // The pattern tells the start or end of the text apart from those of a line,
  // or can match a newline, so each line has to be matched on its own.
  bool line_by_line = false;
};

struct PlanOptions {
  bool literal = false;
  bool ignore_case = false;
};

// `pattern` must be one that RE2 accepts.
Plan MakePlan(std::string_view pattern, const PlanOptions& options);

}  // namespace trawl
