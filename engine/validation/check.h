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
#include <string_view>

#include "core/planner.h"
#include "core/searcher.h"
#include "corpus.h"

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
    kTooLong,        // over the engine's own limit on patterns
    kScanTimeout,    // the plain scan took too long, so there is no answer to compare with
    kEngineTimeout,  // the scan finished in time but the engine did not
  };
  Status status = Status::kChecked;
  uint64_t lines_matched = 0;
  uint64_t matches_checked = 0;     // matches that the plan was checked against
  bool narrowed = false;            // the index ruled something out
  std::optional<Disagreement> wrong_answer;
  // The plan rules out a string that the pattern matches. This is a bug in the
  // planner even if the rest of the line happens to hide it from the answer.
  std::optional<Disagreement> wrong_plan;
};

struct Query {
  std::string pattern;
  bool literal = false;
  bool ignore_case = false;
};

Outcome Check(const Corpus& corpus, const Query& query, std::chrono::milliseconds budget);

// Whether a file consisting of just `text` could be among the candidates.
bool PlanAdmits(const Plan& plan, std::string_view text);

}  // namespace trawl::validation
