#include "core/trigram_query.h"

#include <algorithm>
#include <cstdio>
#include <iterator>
#include <utility>

#include "core/trigram.h"

namespace trawl {
namespace {

using Op = TrigramQuery::Op;

// A larger query costs more to run than it saves. Dropping terms from an AND
// only weakens it; an OR cannot lose terms, so it becomes All() instead.
constexpr size_t kMaxQuerySize = 2000;

void MergeUnique(std::vector<uint32_t>* into, const std::vector<uint32_t>& from) {
  std::vector<uint32_t> merged;
  merged.reserve(into->size() + from.size());
  std::set_union(into->begin(), into->end(), from.begin(), from.end(), std::back_inserter(merged));
  *into = std::move(merged);
}

bool Equal(const TrigramQuery& a, const TrigramQuery& b) {
  return a.op == b.op && a.trigrams == b.trigrams &&
         std::equal(a.subs.begin(), a.subs.end(), b.subs.begin(), b.subs.end(), Equal);
}

// A lone trigram reads the same as an AND or an OR.
bool IsSingle(const TrigramQuery& q) { return q.trigrams.size() == 1 && q.subs.empty(); }

TrigramQuery Combine(Op op, TrigramQuery a, TrigramQuery b) {
  if (a.op != op && !IsSingle(a)) {
    a = {.op = op, .trigrams = {}, .subs = {std::move(a)}};
  }
  a.op = op;
  if (b.op == op || IsSingle(b)) {
    MergeUnique(&a.trigrams, b.trigrams);
    for (TrigramQuery& sub : b.subs) {
      if (std::none_of(a.subs.begin(), a.subs.end(), [&](const auto& s) { return Equal(s, sub); })) {
        a.subs.push_back(std::move(sub));
      }
    }
  } else if (std::none_of(a.subs.begin(), a.subs.end(), [&](const auto& s) { return Equal(s, b); })) {
    a.subs.push_back(std::move(b));
  }
  // In "x or (x and y)" the second half adds nothing, and likewise with "and"
  // and "or" swapped.
  std::erase_if(a.subs, [&](const TrigramQuery& sub) {
    return std::any_of(sub.trigrams.begin(), sub.trigrams.end(),
                       [&](uint32_t t) { return std::binary_search(a.trigrams.begin(), a.trigrams.end(), t); });
  });
  if (a.trigrams.empty() && a.subs.size() == 1) return std::move(a.subs.front());
  return a;
}

void AppendTrigram(uint32_t trigram, std::string* out) {
  for (int shift : {16, 8, 0}) {
    const auto c = static_cast<unsigned char>(trigram >> shift);
    if (c >= 0x20 && c < 0x7F) {
      out->push_back(static_cast<char>(c));
    } else {
      char hex[5];
      std::snprintf(hex, sizeof(hex), "\\x%02x", c);
      out->append(hex);
    }
  }
}

}  // namespace

TrigramQuery TrigramQuery::ForString(std::string_view s) {
  if (s.size() < 3) return All();
  TrigramQuery q{.op = Op::kAnd, .trigrams = {}, .subs = {}};
  for (size_t i = 0; i + 2 < s.size(); ++i) {
    q.trigrams.push_back(Trigram(FoldAscii(static_cast<unsigned char>(s[i])),
                                 FoldAscii(static_cast<unsigned char>(s[i + 1])),
                                 FoldAscii(static_cast<unsigned char>(s[i + 2]))));
  }
  std::sort(q.trigrams.begin(), q.trigrams.end());
  q.trigrams.erase(std::unique(q.trigrams.begin(), q.trigrams.end()), q.trigrams.end());
  return q;
}

TrigramQuery TrigramQuery::And(TrigramQuery a, TrigramQuery b) {
  if (a.op == Op::kNone || b.op == Op::kNone) return None();
  if (a.op == Op::kAll) return b;
  if (b.op == Op::kAll) return a;
  if (a.Size() + b.Size() > kMaxQuerySize) return a;
  return Combine(Op::kAnd, std::move(a), std::move(b));
}

TrigramQuery TrigramQuery::Or(TrigramQuery a, TrigramQuery b) {
  if (a.op == Op::kAll || b.op == Op::kAll) return All();
  if (a.op == Op::kNone) return b;
  if (b.op == Op::kNone) return a;
  if (a.Size() + b.Size() > kMaxQuerySize) return All();
  return Combine(Op::kOr, std::move(a), std::move(b));
}

size_t TrigramQuery::Size() const {
  size_t n = 1 + trigrams.size();
  for (const TrigramQuery& sub : subs) n += sub.Size();
  return n;
}

std::string TrigramQuery::ToString() const {
  if (op == Op::kAll) return "ALL";
  if (op == Op::kNone) return "NONE";
  const char separator = op == Op::kAnd ? ' ' : '|';
  std::string out;
  for (uint32_t t : trigrams) {
    if (!out.empty()) out.push_back(separator);
    AppendTrigram(t, &out);
  }
  for (const TrigramQuery& sub : subs) {
    if (!out.empty()) out.push_back(separator);
    out += sub.op == Op::kAnd ? "(" + sub.ToString() + ")" : sub.ToString();
  }
  return op == Op::kOr ? "(" + out + ")" : out;
}

namespace {

// The lists were checked when the segment was opened, but the system may drop
// their pages and read them again from a disk that has failed since. Nothing
// after the first bad id is used.
std::vector<uint32_t> ReadAll(PostingCursor cursor, uint32_t chunk_count) {
  std::vector<uint32_t> chunks;
  chunks.reserve(std::min(cursor.count(), chunk_count));
  for (uint32_t next_valid = 0; cursor.Valid(); cursor.Next()) {
    const uint32_t chunk = cursor.Id();
    if (chunk < next_valid || chunk >= chunk_count) break;
    chunks.push_back(chunk);
    next_valid = chunk + 1;
  }
  return chunks;
}

void IntersectWith(PostingCursor cursor, std::vector<uint32_t>* chunks) {
  size_t kept = 0;
  for (uint32_t chunk : *chunks) {
    cursor.Seek(chunk);
    if (!cursor.Valid()) break;
    if (cursor.Id() == chunk) (*chunks)[kept++] = chunk;
  }
  chunks->resize(kept);
}

// How many ids evaluating the query would read at most.
size_t CountPostings(const TrigramQuery& query, const Segment& segment) {
  size_t n = 0;
  for (uint32_t trigram : query.trigrams) n += segment.Frequency(trigram);
  for (const TrigramQuery& sub : query.subs) n += CountPostings(sub, segment);
  return n;
}

Candidates EvaluateAnd(const TrigramQuery& query, const Segment& segment) {
  // Shortest list first: it bounds the work done on all the others.
  std::vector<PostingCursor> cursors;
  cursors.reserve(query.trigrams.size());
  for (uint32_t trigram : query.trigrams) {
    auto cursor = segment.Find(trigram);
    if (!cursor) return {};
    cursors.push_back(*std::move(cursor));
  }
  std::sort(cursors.begin(), cursors.end(), [](const auto& a, const auto& b) { return a.count() < b.count(); });

  Candidates result{.all = true, .chunks = {}};
  for (PostingCursor& cursor : cursors) {
    if (result.all) {
      result = {.all = false, .chunks = ReadAll(std::move(cursor), segment.chunk_count())};
    } else {
      IntersectWith(std::move(cursor), &result.chunks);
    }
    if (result.chunks.empty()) return result;
  }
  for (const TrigramQuery& sub : query.subs) {
    // Reading long lists to narrow down a few chunks costs more than simply
    // searching those chunks.
    constexpr size_t kPostingsWorthReadingPerChunk = 64;
    if (!result.all && CountPostings(sub, segment) > result.chunks.size() * kPostingsWorthReadingPerChunk) continue;
    Candidates other = Evaluate(sub, segment);
    if (other.all) continue;
    if (result.all) {
      result = std::move(other);
    } else {
      const auto end = std::set_intersection(result.chunks.begin(), result.chunks.end(), other.chunks.begin(),
                                             other.chunks.end(), result.chunks.begin());
      result.chunks.erase(end, result.chunks.end());
    }
    if (!result.all && result.chunks.empty()) return result;
  }
  return result;
}

Candidates EvaluateOr(const TrigramQuery& query, const Segment& segment) {
  // Lists overlap a lot, so marking chunks in a table beats merging the lists.
  std::vector<bool> seen(segment.chunk_count(), false);
  const auto mark = [&](uint32_t chunk) {
    if (chunk < seen.size()) seen[chunk] = true;
  };
  for (uint32_t trigram : query.trigrams) {
    auto cursor = segment.Find(trigram);
    if (!cursor) continue;
    for (; cursor->Valid(); cursor->Next()) mark(cursor->Id());
  }
  for (const TrigramQuery& sub : query.subs) {
    const Candidates other = Evaluate(sub, segment);
    if (other.all) return other;
    for (uint32_t chunk : other.chunks) mark(chunk);
  }
  Candidates result;
  for (uint32_t chunk = 0; chunk < seen.size(); ++chunk) {
    if (seen[chunk]) result.chunks.push_back(chunk);
  }
  return result;
}

}  // namespace

Candidates Evaluate(const TrigramQuery& query, const Segment& segment) {
  switch (query.op) {
    case Op::kAll:
      return {.all = true, .chunks = {}};
    case Op::kNone:
      return {};
    case Op::kAnd:
      return EvaluateAnd(query, segment);
    case Op::kOr:
      return EvaluateOr(query, segment);
  }
  return {.all = true, .chunks = {}};
}

}  // namespace trawl
