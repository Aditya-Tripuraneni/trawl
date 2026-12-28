#include "core/affixes.h"

#include <algorithm>
#include <cstddef>
#include <cstdint>
#include <set>
#include <string>
#include <utility>
#include <vector>

namespace trawl {
namespace {

constexpr size_t kMaxExact = 64;    // strings tracked exactly
constexpr size_t kMaxEdges = 64;    // prefixes or suffixes tracked
constexpr size_t kEdgeBytes = 2;    // enough to complete a trigram with what comes next
constexpr size_t kMaxTerms = 2000;  // a longer list of alternatives says too little
constexpr int kMaxCopies = 3;       // copies of x analysed in x{n}

// What the trigrams of a text must satisfy if it has one of the strings. Built
// in one go, because adding strings one by one with TrigramQuery::Or() takes
// time quadratic in their number.
template <typename Strings>
TrigramQuery AnyOf(const Strings& strings) {
  if (strings.empty()) return TrigramQuery::None();
  if (strings.size() == 1) return TrigramQuery::ForString(*strings.begin());
  TrigramQuery any{.op = TrigramQuery::Op::kOr, .trigrams = {}, .subs = {}};
  std::vector<TrigramQuery> longer;
  for (const std::string& s : strings) {
    if (s.size() < 3) return TrigramQuery::All();
    TrigramQuery all = TrigramQuery::ForString(s);
    if (all.trigrams.size() == 1) {
      any.trigrams.push_back(all.trigrams.front());
    } else {
      longer.push_back(std::move(all));
    }
  }
  std::sort(any.trigrams.begin(), any.trigrams.end());
  any.trigrams.erase(std::unique(any.trigrams.begin(), any.trigrams.end()), any.trigrams.end());

  size_t size = 1 + any.trigrams.size();
  std::set<std::vector<uint32_t>> seen;
  for (TrigramQuery& all : longer) {
    if (size > kMaxTerms) break;
    // A text with this string may have one of the trigrams above anyway.
    const bool covered = std::any_of(all.trigrams.begin(), all.trigrams.end(), [&](uint32_t t) {
      return std::binary_search(any.trigrams.begin(), any.trigrams.end(), t);
    });
    if (covered || !seen.insert(all.trigrams).second) continue;
    size += all.Size();
    any.subs.push_back(std::move(all));
  }
  if (size > kMaxTerms) return TrigramQuery::All();
  if (any.trigrams.empty() && any.subs.size() == 1) return std::move(any.subs.front());
  // A single trigram is written as an AND everywhere.
  if (any.trigrams.size() == 1 && any.subs.empty()) any.op = TrigramQuery::Op::kAnd;
  return any;
}

size_t ShortestLength(const StringSet& strings) {
  size_t shortest = std::string::npos;
  for (const std::string& s : strings) shortest = std::min(shortest, s.size());
  return shortest;
}

// The same for all strings made of one from `a` and one from `b`.
TrigramQuery AnyOfJoined(const StringSet& a, const StringSet& b) {
  if (a.empty() || b.empty()) return TrigramQuery::None();
  const size_t shortest = ShortestLength(a) + ShortestLength(b);
  if (shortest < 3) return TrigramQuery::All();
  // Three bytes make one term, and four make two and the AND around them.
  if (a.size() * b.size() * (shortest == 3 ? 1 : 3) > kMaxTerms) return TrigramQuery::All();
  std::vector<std::string> joined;
  joined.reserve(a.size() * b.size());
  for (const std::string& x : a) {
    for (const std::string& y : b) joined.push_back(x + y);
  }
  return AnyOf(joined);
}

// All strings made of one from `a` and one from `b`, unless there are too many.
std::optional<StringSet> JoinExactly(const StringSet& a, const StringSet& b) {
  StringSet out;
  for (const std::string& x : a) {
    for (const std::string& y : b) {
      out.insert(x + y);
      if (out.size() > kMaxExact) return std::nullopt;
    }
  }
  return out;
}

// The two ends of a string, as arguments for the functions below.
struct Front {
  static std::string Cut(const std::string& s, size_t n) { return s.substr(0, n); }
  static std::string Join(const std::string& outer, const std::string& inner) { return outer + inner; }
};
struct Back {
  static std::string Cut(const std::string& s, size_t n) { return s.substr(s.size() - std::min(n, s.size())); }
  static std::string Join(const std::string& outer, const std::string& inner) { return inner + outer; }
};

template <typename End>
StringSet CutAll(const StringSet& strings, size_t keep) {
  StringSet out;
  for (const std::string& s : strings) out.insert(End::Cut(s, keep));
  return out;
}

// The ends of all strings made of one from `outer` and, further from the end,
// one from `inner`. They are cut down until there are few enough. Goes through
// the ends only, since the strings themselves can be thousands.
template <typename End>
StringSet EdgesOfJoined(const StringSet& outer, const StringSet& inner) {
  for (size_t keep = kEdgeBytes; keep > 0; --keep) {
    StringSet edges;
    for (const std::string& x : CutAll<End>(outer, keep)) {
      if (edges.size() > kMaxEdges) break;
      if (x.size() == keep) {
        edges.insert(x);
        continue;
      }
      for (const std::string& y : CutAll<End>(inner, keep - x.size())) {
        if (edges.size() > kMaxEdges) break;
        edges.insert(End::Join(x, y));
      }
    }
    if (edges.contains("")) break;
    if (edges.size() <= kMaxEdges) return edges;
  }
  return {""};
}

template <typename End>
StringSet Edges(const StringSet& strings) {
  return EdgesOfJoined<End>(strings, {""});
}

}  // namespace

void Affixes::Open() {
  if (!exact) return;
  query = TrigramQuery::And(std::move(query), AnyOf(*exact));
  prefixes = Edges<Front>(*exact);
  suffixes = Edges<Back>(*exact);
  exact.reset();
}

void Affixes::Shrink() {
  if (exact) {
    const bool long_enough = !exact->empty() && ShortestLength(*exact) > 3;
    if (exact->size() > kMaxExact || long_enough) Open();
  } else {
    prefixes = Edges<Front>(prefixes);
    suffixes = Edges<Back>(suffixes);
  }
}

Affixes Concat(Affixes a, Affixes b) {
  Affixes out;
  const bool a_exact = a.exact.has_value();
  const bool b_exact = b.exact.has_value();
  if (a_exact && b_exact) {
    out.exact = JoinExactly(*a.exact, *b.exact);
    if (out.exact) {
      out.query = TrigramQuery::And(std::move(a.query), std::move(b.query));
      out.Shrink();
      return out;
    }
  }
  const StringSet& ends = a_exact ? *a.exact : a.suffixes;
  const StringSet& starts = b_exact ? *b.exact : b.prefixes;
  TrigramQuery joint = AnyOfJoined(ends, starts);
  if (a_exact) out.prefixes = EdgesOfJoined<Front>(*a.exact, starts);
  if (b_exact) out.suffixes = EdgesOfJoined<Back>(*b.exact, ends);
  if (!a_exact || !b_exact) {
    a.Open();
    b.Open();
  }
  if (!a_exact) out.prefixes = std::move(a.prefixes);
  if (!b_exact) out.suffixes = std::move(b.suffixes);
  out.query = TrigramQuery::And(TrigramQuery::And(std::move(a.query), std::move(b.query)), std::move(joint));
  return out;
}

Affixes Alternate(Affixes a, Affixes b) {
  // Both queries hold for their own strings, so only their OR holds here.
  if (a.exact && b.exact) {
    a.exact->merge(*b.exact);
  } else {
    a.Open();
    b.Open();
    a.prefixes.merge(b.prefixes);
    a.suffixes.merge(b.suffixes);
  }
  a.query = TrigramQuery::Or(std::move(a.query), std::move(b.query));
  a.Shrink();
  return a;
}

Affixes Repeat(const Affixes& a, int min, bool more) {
  Affixes out = a;
  // Copies bring nothing new to the query except where they touch.
  Affixes copy = a;
  copy.query = TrigramQuery::All();
  for (int i = 1; i < std::min(min, kMaxCopies); ++i) out = Concat(std::move(out), copy);
  // Longer matches start and end with these strings and contain them.
  if (more || min > kMaxCopies) out.Open();
  return out;
}

}  // namespace trawl
