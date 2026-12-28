// Works out, from a regular expression alone, what the index can rule out.
//
// The rule that matters: a plan may be too weak, never too strong. Every
// string the pattern matches must satisfy the plan. Syntax the planner does not
// follow therefore yields the plan that rules out nothing.
//
// Three things are worked out side by side: trigrams for the index
// (affixes.h), and literals and byte sets for finding the lines that may match
// without a regex engine (required_literals.h, required_window.h).
//
// Everything is folded to ASCII lower case, because the index is. RE2 also
// lets "k" match U+212A and "s" match U+017F when ignoring case; plans do not
// account for that, so whoever runs a plan with `folds_case` set must scan the
// chunks in Segment::exotic_chunks() in full.
#pragma once

#include <string_view>

#include "core/required_literals.h"
#include "core/required_window.h"
#include "core/trigram_query.h"

namespace trawl {

struct Plan {
  TrigramQuery query;
  RequiredLiterals literals;
  RequiredWindow window;
  bool folds_case = false;
  // The pattern tells the start or end of the text apart from those of a line,
  // or can match a newline, so each line has to be matched on its own.
  bool line_by_line = false;
  // Something in the pattern may be repeated without limit, so that no length
  // is the longest that a match can have.
  bool unbounded = false;
};

struct PlanOptions {
  bool literal = false;
  bool ignore_case = false;
};

// `pattern` must be one that RE2 accepts.
Plan MakePlan(std::string_view pattern, const PlanOptions& options);

}  // namespace trawl
