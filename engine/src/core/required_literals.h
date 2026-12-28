// What a part of a regular expression says about literal strings.
#pragma once

#include <cstddef>
#include <optional>
#include <string>
#include <vector>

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

// A run of literal characters.
struct LiteralRun {
  std::string text;
  Edge before = Edge::kNone;
  Edge after = Edge::kNone;
  bool folded = false;  // holds a letter that matches either case
  bool cased = false;   // holds a letter that matches one case
  bool pure = true;     // nothing is required beyond the text and its edges

  static LiteralRun ZeroWidth(Edge before, Edge after, bool pure) {
    return {.text = "", .before = before, .after = after, .folded = false, .cased = false, .pure = pure};
  }

  void Append(const LiteralRun& next);
  // `whole` says that the run is all of the pattern.
  RequiredLiterals ToLiterals(bool whole) const;
};

struct LiteralFacts {
  std::optional<LiteralRun> run;  // set if the part matches exactly one string
  RequiredLiterals best;          // otherwise, the best that is known

  static LiteralFacts Unknown() { return {}; }
  static LiteralFacts Exactly(LiteralRun run) { return {.run = std::move(run), .best = {}}; }

  RequiredLiterals Best() const { return run ? run->ToLiterals(/*whole=*/false) : best; }
};

LiteralFacts Alternate(const LiteralFacts& a, const LiteralFacts& b);
// At least one copy.
LiteralFacts Repeat(const LiteralFacts& a);

// Joins parts in sequence, stitching neighbouring literals together.
class LiteralSequence {
 public:
  void Append(LiteralFacts part);
  LiteralFacts Finish() &&;

 private:
  LiteralRun run_;
  bool single_run_ = true;
  RequiredLiterals best_;
};

}  // namespace trawl
