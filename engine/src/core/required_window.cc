#include "core/required_window.h"

#include <algorithm>
#include <cmath>
#include <cstddef>
#include <utility>

namespace trawl {
namespace {

int Rarity(const ByteSet& set) {
  constexpr double kRarest = 1e-6;
  return static_cast<int>(std::lround(-16 * std::log2(std::max(set.Frequency(), kRarest))));
}

bool MatchesEmpty(const RequiredWindow& w) { return w.window.empty() && w.is_match; }

// Keeps the first bytes, or the last ones, of a window that is too long.
RequiredWindow Truncate(RequiredWindow w, bool keep_first) {
  if (w.window.size() <= kMaxWindow) return w;
  const auto begin = keep_first ? w.window.begin() + kMaxWindow : w.window.begin();
  const auto end = keep_first ? w.window.end() : w.window.end() - kMaxWindow;
  for (auto set = begin; set != end; ++set) w.rarity -= Rarity(*set);
  w.window.erase(begin, end);
  w.is_match = false;
  return w;
}

RequiredWindow Join(const RequiredWindow& a, const RequiredWindow& b) {
  RequiredWindow out = a;
  out.window.insert(out.window.end(), b.window.begin(), b.window.end());
  out.rarity += b.rarity;
  out.is_match = a.is_match && b.is_match;
  return out;
}

// A window that is a match is contained in every match, so nothing else that
// every match contains can be rarer.
bool IsBetter(const RequiredWindow& a, const RequiredWindow& b) {
  if (a.window.empty() || b.window.empty()) return !a.window.empty();
  if (a.is_match != b.is_match) return a.is_match;
  return a.rarity > b.rarity;
}

void KeepBetter(const RequiredWindow& candidate, RequiredWindow* best) {
  if (IsBetter(candidate, *best)) *best = candidate;
}

// What starts or ends each match of either `a` or `b`.
RequiredWindow Either(const RequiredWindow& a, const RequiredWindow& b, bool align_first) {
  RequiredWindow out;
  const size_t size = std::min(a.window.size(), b.window.size());
  const size_t skip_a = align_first ? 0 : a.window.size() - size;
  const size_t skip_b = align_first ? 0 : b.window.size() - size;
  size_t differing = 0;
  for (size_t i = 0; i < size; ++i) {
    ByteSet set = a.window[skip_a + i];
    differing += !(set == b.window[skip_b + i]);
    set.Merge(b.window[skip_b + i]);
    out.window.push_back(set);
    out.rarity += Rarity(set);
  }
  if (size == 0) {
    out.is_match = MatchesEmpty(a) || MatchesEmpty(b);
  } else {
    // With two differing places, the first half of one and the second half of
    // the other would fit too.
    out.is_match = a.is_match && b.is_match && a.window.size() == b.window.size() && differing <= 1;
  }
  return out;
}

}  // namespace

WindowFacts WindowFacts::Empty() {
  const RequiredWindow empty{.window = {}, .rarity = 0, .is_match = true};
  return {.fixed = true, .prefix = empty, .suffix = empty, .best = {}};
}

WindowFacts WindowFacts::Byte(ByteSet set, bool exact) {
  const RequiredWindow byte{.window = {set}, .rarity = Rarity(set), .is_match = exact};
  return {.fixed = true, .prefix = byte, .suffix = byte, .best = byte};
}

WindowFacts WindowFacts::Character(ByteSet set) {
  WindowFacts out = Byte(set, /*exact=*/false);
  out.fixed = false;
  return out;
}

WindowFacts Concat(const WindowFacts& a, const WindowFacts& b) {
  WindowFacts out;
  // Something that is a match of one part is a match of both only if the other
  // part can be empty.
  const auto with_other = [](RequiredWindow w, bool other_can_be_empty) {
    w.is_match &= other_can_be_empty;
    return w;
  };
  const bool a_empty = MatchesEmpty(a.prefix);
  const bool b_empty = MatchesEmpty(b.prefix);
  const RequiredWindow joint = Join(a.suffix, b.prefix);

  out.fixed = a.fixed && b.fixed && joint.window.size() <= kMaxWindow;
  out.prefix = Truncate(a.fixed ? joint : with_other(a.prefix, b_empty), /*keep_first=*/true);
  out.suffix = Truncate(b.fixed ? joint : with_other(b.suffix, a_empty), /*keep_first=*/false);
  out.best = with_other(a.best, b_empty);
  KeepBetter(with_other(b.best, a_empty), &out.best);
  KeepBetter(Truncate(joint, /*keep_first=*/true), &out.best);
  return out;
}

WindowFacts Alternate(const WindowFacts& a, const WindowFacts& b) {
  WindowFacts out;
  out.prefix = Either(a.prefix, b.prefix, /*align_first=*/true);
  out.suffix = Either(a.suffix, b.suffix, /*align_first=*/false);
  out.fixed = a.fixed && b.fixed && a.prefix.window.size() == b.prefix.window.size();
  out.best = Either(a.best, b.best, /*align_first=*/true);
  KeepBetter(out.prefix, &out.best);
  KeepBetter(out.suffix, &out.best);
  return out;
}

WindowFacts Repeat(const WindowFacts& a, int min, bool more) {
  WindowFacts out = WindowFacts::Empty();
  for (int i = 0; i < min; ++i) {
    WindowFacts longer = Concat(out, a);
    // Soon the windows are full, and then further copies change nothing.
    if (longer == out) break;
    out = std::move(longer);
  }
  if (more) out.fixed = false;
  return out;
}

}  // namespace trawl
