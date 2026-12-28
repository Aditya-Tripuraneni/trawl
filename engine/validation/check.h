// Compares the engine with the definition of a correct answer.
//
// The definition: split every file into lines and run RE2 on each line by
// itself, with nothing between RE2 and the pattern. Whatever the engine does to
// be faster must not show.
#pragma once

#include <chrono>
#include <cstdint>
#include <optional>
#include <string>

#include "core/searcher.h"
#include "corpus.h"
#include "re2/re2.h"

namespace trawl::validation {

struct Disagreement {
  std::string what;
  uint32_t doc = 0;
  uint32_t line = 0;  // 0 if it is not about one line
  std::string text;   // of that line
};

struct Outcome {
  enum class Status {
    kChecked,
    kRejected,       // RE2 does not accept the pattern
    kTooLong,        // empty, or over the engine's limit on the length of patterns
    kTooComplex,     // over its limit on the size of the compiled pattern
    kScanTimeout,    // the plain scan took too long, so there is no answer to compare with
    kEngineTimeout,  // the scan finished in time but the engine did not
    kSkippedLines,   // the engine left out lines too long for the pattern, and says so
  };
  Status status = Status::kChecked;
  uint64_t lines_matched = 0;
  uint64_t matches_checked = 0;  // matches that the plan was checked against
  bool narrowed = false;         // the index ruled something out
  bool has_window = false;       // the plan names bytes that every match contains
  bool window_is_match = false;  // and says that they are all it takes
  bool many_misses = false;      // see made_text.h
  std::optional<Disagreement> wrong_answer;
  // The plan rules out a string that the pattern matches, or takes one for a
  // match that is none. This is a bug in the planner even if the rest of the
  // line, or the choice of another shortcut, hides it from the answer.
  std::optional<Disagreement> wrong_plan;
};

struct Query {
  std::string pattern;
  bool literal = false;
  bool ignore_case = false;
};

// How plain RE2 reads a query.
RE2::Options ReferenceOptions(const Query& query);

Outcome Check(const Corpus& corpus, const Query& query, std::chrono::milliseconds budget);

}  // namespace trawl::validation
