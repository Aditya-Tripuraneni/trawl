#include "core/affixes.h"

#include <algorithm>
#include <cstddef>
#include <utility>

namespace trawl {
namespace {

constexpr size_t kMaxExact = 64;  // strings tracked exactly
constexpr size_t kMaxEdges = 64;  // prefixes or suffixes tracked
constexpr int kMaxCopies = 3;     // copies of x analysed in x{n}

StringSet Cross(const StringSet& a, const StringSet& b) {
  StringSet out;
  for (const std::string& x : a) {
    for (const std::string& y : b) out.insert(x + y);
  }
  return out;
}

TrigramQuery AnyOf(const StringSet& strings) {
  TrigramQuery q = TrigramQuery::None();
  for (const std::string& s : strings) q = TrigramQuery::Or(std::move(q), TrigramQuery::ForString(s));
  return q;
}

// Cuts prefixes or suffixes down until there are few enough.
template <typename Cut>
void ShrinkEdges(StringSet* edges, TrigramQuery* query, Cut cut) {
  *query = TrigramQuery::And(std::move(*query), AnyOf(*edges));
  // Two bytes are enough to complete a trigram with whatever comes next.
  for (size_t keep = 2;; --keep) {
    StringSet shorter;
    for (const std::string& s : *edges) shorter.insert(cut(s, keep));
    *edges = std::move(shorter);
    if (edges->size() <= kMaxEdges || keep == 0) break;
  }
  if (edges->contains("")) *edges = {""};
}

}  // namespace

void Affixes::Open() {
  if (!exact) return;
  query = TrigramQuery::And(std::move(query), AnyOf(*exact));
  prefixes = suffixes = *std::exchange(exact, std::nullopt);
}

void Affixes::Shrink() {
  if (exact) {
    const auto shortest = std::min_element(exact->begin(), exact->end(),
                                           [](const auto& a, const auto& b) { return a.size() < b.size(); });
    const bool long_enough = shortest != exact->end() && shortest->size() > 3;
    if (exact->size() <= kMaxExact && !long_enough) return;
    Open();
  }
  ShrinkEdges(&prefixes, &query, [](const std::string& s, size_t n) { return s.substr(0, n); });
  ShrinkEdges(&suffixes, &query,
              [](const std::string& s, size_t n) { return s.substr(s.size() - std::min(n, s.size())); });
}

Affixes Concat(Affixes a, Affixes b) {
  Affixes out;
  if (a.exact && b.exact) {
    out.exact = Cross(*a.exact, *b.exact);
    out.query = TrigramQuery::And(std::move(a.query), std::move(b.query));
    out.Shrink();
    return out;
  }
  const bool a_exact = a.exact.has_value();
  const bool b_exact = b.exact.has_value();
  a.Open();
  b.Open();
  const StringSet joint = Cross(a.suffixes, b.prefixes);
  out.query = TrigramQuery::And(TrigramQuery::And(std::move(a.query), std::move(b.query)), AnyOf(joint));
  out.prefixes = a_exact ? Cross(a.prefixes, b.prefixes) : std::move(a.prefixes);
  out.suffixes = b_exact ? Cross(a.suffixes, b.suffixes) : std::move(b.suffixes);
  out.Shrink();
  return out;
}

Affixes Alternate(Affixes a, Affixes b) {
  if (a.exact && b.exact) {
    a.exact->merge(*b.exact);
    // Both queries hold for their own strings, so only their OR holds here.
    a.query = TrigramQuery::Or(std::move(a.query), std::move(b.query));
  } else {
    a.Open();
    b.Open();
    a.prefixes.merge(b.prefixes);
    a.suffixes.merge(b.suffixes);
    a.query = TrigramQuery::Or(std::move(a.query), std::move(b.query));
  }
  a.Shrink();
  return a;
}

Affixes Repeat(const Affixes& a, int min, bool more) {
  Affixes out = a;
  // Copies bring nothing new to the query except where they touch.
  Affixes copy = a;
  copy.query = TrigramQuery::All();
  for (int i = 1; i < std::min(min, kMaxCopies); ++i) out = Concat(std::move(out), copy);
  if (more || min > kMaxCopies) {
    // Longer matches start and end with these strings and contain them.
    out.Open();
    out.Shrink();
  }
  return out;
}

}  // namespace trawl
