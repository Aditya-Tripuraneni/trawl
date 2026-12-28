// What a part of a regular expression says about trigrams.
//
// This is the analysis Russ Cox described for Google Code Search: keep, for
// each part, either the exact set of strings it can match or the sets of
// prefixes and suffixes those strings can have, and turn these sets into
// trigrams as they grow.
#pragma once

#include <optional>
#include <set>
#include <string>

#include "core/trigram_query.h"

namespace trawl {

using StringSet = std::set<std::string>;

// Either `exact` holds all strings the part can match, or each of them starts
// with something in `prefixes`, ends with something in `suffixes`, and
// satisfies `query`. An empty string in either set means nothing is known about
// that end. Everything is folded to ASCII lower case, because the index is.
struct Affixes {
  std::optional<StringSet> exact;
  StringSet prefixes;
  StringSet suffixes;
  TrigramQuery query;

  static Affixes Exactly(StringSet s) { return {.exact = std::move(s), .prefixes = {}, .suffixes = {}, .query = {}}; }
  static Affixes Unknown() { return {.exact = {}, .prefixes = {""}, .suffixes = {""}, .query = {}}; }

  // Trades the exact set for prefixes and suffixes.
  void Open();
  // Bounds the sets, first moving what they imply into the query.
  void Shrink();
};

Affixes Concat(Affixes a, Affixes b);
Affixes Alternate(Affixes a, Affixes b);
// At least `min` copies, which is not 0, and more if `more` is set.
Affixes Repeat(const Affixes& a, int min, bool more);

}  // namespace trawl
