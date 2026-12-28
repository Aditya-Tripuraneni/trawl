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
// files in Segment::exotic_docs() in full.
#pragma once

#include <string>
#include <string_view>

#include "core/trigram_query.h"

namespace trawl {

// A string that every match contains.
struct RequiredLiteral {
  std::string text;        // lower case if ignore_case
  bool ignore_case = false;
  bool is_whole = false;  // the pattern is just this string

  bool empty() const { return text.empty(); }
};

struct Plan {
  TrigramQuery query;
  RequiredLiteral literal;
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
