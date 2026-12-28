// What a part of a regular expression says about bytes in a row.
//
// Where a pattern has no literal worth looking for, such as in "[A-Z]{20}",
// it may still be known that every match holds a run of bytes that each come
// from a small set. See window.h for how these are found.
#pragma once

#include "core/window.h"

namespace trawl {

// Every match contains bytes that fit `window`, unless it is empty.
struct RequiredWindow {
  Window window;
  // About one place in 2^(rarity / 16) fits in source code, if neighbouring
  // bytes have nothing to do with each other. A whole number, so that adding
  // and taking away bytes keeps it exact.
  int rarity = 0;
  // Also, any bytes that fit are a match by themselves, so that a line matches
  // if and only if the window is found in it.
  bool is_match = false;

  bool operator==(const RequiredWindow&) const = default;
};

struct WindowFacts {
  // Every match is as long as `prefix`, which is then equal to `suffix`.
  bool fixed = false;
  RequiredWindow prefix;  // what every match starts with
  RequiredWindow suffix;  // what every match ends with
  RequiredWindow best;    // the rarest thing that every match contains

  static WindowFacts Unknown() { return {}; }
  // Matches the empty string, but only in some places: "^", "\b" and so on.
  static WindowFacts Assertion() { return {.fixed = true, .prefix = {}, .suffix = {}, .best = {}}; }
  // Matches the empty string anywhere.
  static WindowFacts Empty();
  // One byte. `exact` says that every byte in the set does match.
  static WindowFacts Byte(ByteSet set, bool exact);
  // One character that takes one or more bytes, all of them in the set.
  static WindowFacts Character(ByteSet set);

  bool operator==(const WindowFacts&) const = default;
};

WindowFacts Concat(const WindowFacts& a, const WindowFacts& b);
WindowFacts Alternate(const WindowFacts& a, const WindowFacts& b);
// At least `min` copies, and more if `more` is set.
WindowFacts Repeat(const WindowFacts& a, int min, bool more);

}  // namespace trawl
