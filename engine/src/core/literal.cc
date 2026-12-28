#include "core/literal.h"

#include <algorithm>
#include <array>
#include <bit>
#include <cstdint>
#include <cstring>
#include <limits>
#include <tuple>
#include <utility>

#include "core/byte_frequency.h"
#include "core/simd.h"
#include "core/trigram.h"

namespace trawl {
namespace {

bool IsLowerLetter(unsigned char c) { return c >= 'a' && c <= 'z'; }

// One byte of a string to look for. Setting the case bit of the text before
// comparing folds a letter; for anything else the bit is left alone.
struct ByteTest {
  size_t offset;  // from the start of the string
  unsigned char value;
  unsigned char case_bit;

  ByteTest(std::string_view needle, size_t at, bool ignore_case)
      : offset(at),
        value(static_cast<unsigned char>(needle[at])),
        case_bit(ignore_case && IsLowerLetter(value) ? 0x20 : 0) {}
};

#ifdef TRAWL_SIMD
// Finds the first place in [at, end) where both bytes are right and `matches`
// agrees. The text must hold both bytes for each of these places.
template <typename Matches>
TRAWL_SIMD Progress FindBytePair(const char* text, size_t at, size_t end, ByteTest first, ByteTest second,
                                 Matches matches) {
  const Simd::Vector value1 = Simd::Splat(first.value);
  const Simd::Vector case1 = Simd::Splat(first.case_bit);
  const Simd::Vector value2 = Simd::Splat(second.value);
  const Simd::Vector case2 = Simd::Splat(second.case_bit);
  for (; at + Simd::kWidth <= end; at += Simd::kWidth) {
    const char* const p = text + at;
    uint64_t hits = Simd::NonZero(Simd::And(Simd::EqualFolded(Simd::Load(p + first.offset), case1, value1),
                                            Simd::EqualFolded(Simd::Load(p + second.offset), case2, value2)));
    while (hits != 0) {
      const size_t place = at + TakeFirst(&hits);
      if (matches(place)) return {.found = true, .at = place};
    }
  }
  return {.found = false, .at = at};
}

// Finds the first place from `at` on whose first characters, looked up in one
// pair of tables each, have a bucket in common, and where `matches` agrees when
// given the place and the buckets.
template <typename Tables, typename Matches>
TRAWL_SIMD Progress FindInBuckets(std::string_view text, size_t at, const Tables& low, const Tables& high,
                                  Matches matches) {
  constexpr size_t kLength = std::tuple_size_v<Tables>;
  Simd::Vector low_tables[kLength];
  Simd::Vector high_tables[kLength];
  for (size_t k = 0; k < kLength; ++k) {
    low_tables[k] = Simd::LoadTable(low[k].data());
    high_tables[k] = Simd::LoadTable(high[k].data());
  }
  for (; at + Simd::kWidth + kLength - 1 <= text.size(); at += Simd::kWidth) {
    const char* const p = text.data() + at;
    Simd::Vector buckets = Simd::LookUp(low_tables[0], high_tables[0], Simd::Load(p));
    for (size_t k = 1; k < kLength; ++k) {
      buckets = Simd::And(buckets, Simd::LookUp(low_tables[k], high_tables[k], Simd::Load(p + k)));
    }
    uint64_t hits = Simd::NonZero(buckets);
    if (hits == 0) continue;
    std::array<uint8_t, Simd::kWidth> bucket_bits;
    Simd::Store(buckets, bucket_bits.data());
    while (hits != 0) {
      const size_t i = TakeFirst(&hits);
      if (matches(at + i, bucket_bits[i])) return {.found = true, .at = at + i};
    }
  }
  return {.found = false, .at = at};
}
#endif

bool StartsWith(std::string_view text, std::string_view needle, bool ignore_case) {
  if (text.size() < needle.size()) return false;
  if (!ignore_case) return std::memcmp(text.data(), needle.data(), needle.size()) == 0;
  for (size_t i = 0; i < needle.size(); ++i) {
    if (FoldAscii(static_cast<unsigned char>(text[i])) != static_cast<unsigned char>(needle[i])) return false;
  }
  return true;
}

}  // namespace

LiteralFinder::LiteralFinder(std::string_view needle, bool ignore_case) : needle_(needle), ignore_case_(ignore_case) {
  if (ignore_case_) {
    for (char& c : needle_) c = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
  }
  // The two rarest bytes at different offsets; the same one twice if there is
  // only one.
  int best = std::numeric_limits<int>::max();
  int next = best;
  for (size_t i = 0; i < needle_.size(); ++i) {
    const int rank = kByteFrequency[static_cast<unsigned char>(needle_[i])];
    if (rank < best) {
      second_ = first_;
      next = best;
      first_ = i;
      best = rank;
    } else if (rank < next) {
      second_ = i;
      next = rank;
    }
  }
}

bool LiteralFinder::MatchesAt(const char* p) const { return StartsWith({p, needle_.size()}, needle_, ignore_case_); }

size_t LiteralFinder::FindScalar(std::string_view haystack, size_t from) const {
  if (haystack.size() < needle_.size()) return npos;
  for (size_t i = from; i <= haystack.size() - needle_.size(); ++i) {
    if (MatchesAt(haystack.data() + i)) return i;
  }
  return npos;
}

size_t LiteralFinder::Find(std::string_view haystack, size_t from) const {
#ifdef TRAWL_SIMD
  if (!needle_.empty() && haystack.size() >= needle_.size() && HasSimd()) {
    const size_t end = haystack.size() - needle_.size() + 1;  // of the places a match can begin
    const auto matches = [&](size_t at) { return MatchesAt(haystack.data() + at); };
    const Progress progress = FindBytePair(haystack.data(), from, end, ByteTest(needle_, first_, ignore_case_),
                                           ByteTest(needle_, second_, ignore_case_), matches);
    if (progress.found) return progress.at;
    from = progress.at;
  }
#endif
  return FindScalar(haystack, from);
}

MultiLiteralFinder::MultiLiteralFinder(std::vector<std::string> needles, bool ignore_case)
    : ignore_case_(ignore_case), shortest_(std::numeric_limits<size_t>::max()) {
  if (ignore_case) {
    for (std::string& needle : needles) {
      for (char& c : needle) c = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
    }
  }
  // Neighbours in sorted order share their first characters, so putting them
  // in the same bucket keeps the other buckets selective.
  std::sort(needles.begin(), needles.end());
  for (size_t i = 0; i < needles.size(); ++i) {
    std::string& needle = needles[i];
    const size_t bucket = i * kBuckets / needles.size();
    const auto bit = static_cast<uint8_t>(1u << bucket);
    for (size_t k = 0; k < kMinLength; ++k) {
      const auto c = static_cast<unsigned char>(needle[k]);
      for (const unsigned variant : {unsigned{c}, ignore_case && IsLowerLetter(c) ? c & ~0x20u : unsigned{c}}) {
        for (size_t lane : {0, 16}) {
          low_[k][lane + (variant & 0x0F)] |= bit;
          high_[k][lane + (variant >> 4)] |= bit;
        }
      }
    }
    shortest_ = std::min(shortest_, needle.size());
    buckets_[bucket].push_back(std::move(needle));
  }
}

bool MultiLiteralFinder::AnyInBucketsMatches(uint8_t buckets, std::string_view rest) const {
  for (; buckets != 0; buckets = static_cast<uint8_t>(buckets & (buckets - 1))) {
    for (const std::string& needle : buckets_[static_cast<size_t>(std::countr_zero(buckets))]) {
      if (StartsWith(rest, needle, ignore_case_)) return true;
    }
  }
  return false;
}

size_t MultiLiteralFinder::FindScalar(std::string_view haystack, size_t from) const {
  for (size_t i = from; i + shortest_ <= haystack.size(); ++i) {
    if (AnyInBucketsMatches(0xFF, haystack.substr(i))) return i;
  }
  return npos;
}

size_t MultiLiteralFinder::Find(std::string_view haystack, size_t from) const {
#ifdef TRAWL_SIMD
  if (HasSimd()) {
    const auto matches = [&](size_t at, uint8_t buckets) { return AnyInBucketsMatches(buckets, haystack.substr(at)); };
    const Progress progress = FindInBuckets(haystack, from, low_, high_, matches);
    if (progress.found) return progress.at;
    from = progress.at;
  }
#endif
  return FindScalar(haystack, from);
}

}  // namespace trawl
