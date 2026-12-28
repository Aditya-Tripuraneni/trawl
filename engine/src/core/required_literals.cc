#include "core/required_literals.h"

#include <algorithm>
#include <iterator>
#include <limits>
#include <utility>

#include "core/trigram.h"

namespace trawl {
namespace {

constexpr size_t kMaxLiterals = 32;  // strings to look for at once

void FoldString(std::string* s) {
  for (char& c : *s) c = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
}

// Requires both of two edges. False if this code cannot express that.
bool Combine(Edge a, Edge* b) {
  if (*b == Edge::kNone || a == *b) {
    *b = a;
    return true;
  }
  return a == Edge::kNone;
}

// Longer strings are rarer, and fewer strings are quicker to look for.
bool IsBetter(const RequiredLiterals& a, const RequiredLiterals& b) {
  if (a.empty() || b.empty()) return !a.empty();
  if (a.ShortestLength() != b.ShortestLength()) return a.ShortestLength() > b.ShortestLength();
  return a.any_of.size() < b.any_of.size();
}

void KeepBetter(RequiredLiterals candidate, RequiredLiterals* best) {
  if (IsBetter(candidate, *best)) *best = std::move(candidate);
}

// What matches of either `a` or `b` contain.
RequiredLiterals Union(RequiredLiterals a, RequiredLiterals b) {
  if (a.empty() || b.empty() || a.any_of.size() + b.any_of.size() > kMaxLiterals) return {};
  a.is_whole = false;
  a.before = a.after = Edge::kNone;
  a.any_of.insert(a.any_of.end(), std::make_move_iterator(b.any_of.begin()), std::make_move_iterator(b.any_of.end()));
  if (a.ignore_case || b.ignore_case) {
    a.ignore_case = true;
    for (std::string& s : a.any_of) FoldString(&s);
  }
  // Where "abc" is looked for, looking for "xabcy" as well adds nothing.
  std::sort(a.any_of.begin(), a.any_of.end(),
            [](const auto& x, const auto& y) { return x.size() != y.size() ? x.size() < y.size() : x < y; });
  std::vector<std::string> kept;
  for (std::string& s : a.any_of) {
    const bool covered =
        std::any_of(kept.begin(), kept.end(), [&](const auto& k) { return s.find(k) != std::string::npos; });
    if (!covered) kept.push_back(std::move(s));
  }
  a.any_of = std::move(kept);
  return a;
}

}  // namespace

size_t RequiredLiterals::ShortestLength() const {
  size_t shortest = std::numeric_limits<size_t>::max();
  for (const std::string& s : any_of) shortest = std::min(shortest, s.size());
  return any_of.empty() ? 0 : shortest;
}

void LiteralRun::Append(const LiteralRun& next) {
  pure &= next.pure;
  if (text.empty()) {
    // Whatever held at this empty run holds where the next one starts.
    const Edge start = before;
    const Edge end = after;
    *this = {.text = next.text,
             .before = next.before,
             .after = next.after,
             .folded = next.folded,
             .cased = next.cased,
             .pure = pure};
    pure &= Combine(start, &before);
    if (next.text.empty()) {
      pure &= Combine(end, &after);
    } else {
      pure &= end == Edge::kNone;
    }
    return;
  }
  if (next.text.empty()) {
    // A word boundary is the same seen from either side, but no line starts
    // after some text.
    pure &= next.before != Edge::kLineEdge && Combine(next.before, &after) && Combine(next.after, &after);
    return;
  }
  pure &= after == Edge::kNone && next.before == Edge::kNone;
  text += next.text;
  after = next.after;
  folded |= next.folded;
  cased |= next.cased;
}

RequiredLiterals LiteralRun::ToLiterals(bool whole) const {
  if (text.empty()) return {};
  RequiredLiterals out{.any_of = {text},
                       .ignore_case = folded,
                       .is_whole = whole && pure && !(folded && cased),
                       .before = Edge::kNone,
                       .after = Edge::kNone};
  if (out.is_whole) {
    out.before = before;
    out.after = after;
  }
  if (folded) FoldString(&out.any_of[0]);
  return out;
}

LiteralFacts Alternate(const LiteralFacts& a, const LiteralFacts& b) {
  return {.run = {}, .best = Union(a.Best(), b.Best())};
}

LiteralFacts Repeat(const LiteralFacts& a) { return {.run = {}, .best = a.Best()}; }

void LiteralSequence::Append(LiteralFacts part) {
  if (part.run) {
    run_.Append(*part.run);
    return;
  }
  KeepBetter(run_.ToLiterals(false), &best_);
  KeepBetter(std::move(part.best), &best_);
  run_ = {};
  single_run_ = false;
}

LiteralFacts LiteralSequence::Finish() && {
  if (single_run_) return LiteralFacts::Exactly(std::move(run_));
  KeepBetter(run_.ToLiterals(false), &best_);
  return {.run = {}, .best = std::move(best_)};
}

}  // namespace trawl
