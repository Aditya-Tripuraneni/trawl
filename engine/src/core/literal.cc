#include "core/literal.h"

#include <algorithm>
#include <array>
#include <bit>
#include <cstdint>
#include <cstring>
#include <limits>

#include "core/trigram.h"

#if defined(__ARM_NEON)
#include <arm_neon.h>
#elif defined(__AVX2__)
#include <immintrin.h>
#endif

namespace trawl {
namespace {

// Roughly how common a byte is in source code; higher is more common. Only the
// order matters, and only for speed.
int Commonness(unsigned char c) {
  static constexpr auto kRanks = [] {
    std::array<int, 256> ranks{};
    constexpr std::string_view kCommonFirst =
        " etr_nsaiodclpufm\t,hg()b;*x0v-=.>ky/&\n1w2\"RESTA{}IDCN3LOPq4+#MFj:8UBG6z5[]H<|7V'9XKW!YQ\\%JZ?@~^$`";
    int rank = static_cast<int>(kCommonFirst.size());
    for (char ch : kCommonFirst) ranks[static_cast<unsigned char>(ch)] = rank--;
    return ranks;
  }();
  return kRanks[c];
}

bool IsLowerLetter(unsigned char c) { return c >= 'a' && c <= 'z'; }

// Matches one byte value at many positions at once. Setting the case bit
// before comparing folds a letter; for anything else the bit is left alone.
struct ByteTest {
  unsigned char value;
  unsigned char case_bit;

  ByteTest(unsigned char c, bool ignore_case)
      : value(c), case_bit(ignore_case && IsLowerLetter(c) ? 0x20 : 0) {}
};

#if defined(__ARM_NEON)

struct Simd {
  static constexpr size_t kWidth = 16;
  static constexpr int kBitsPerByte = 4;  // in the masks below
  using Vector = uint8x16_t;

  static Vector Splat(unsigned char c) { return vdupq_n_u8(c); }
  static Vector Load(const char* p) { return vld1q_u8(reinterpret_cast<const uint8_t*>(p)); }
  static Vector LoadTable(const uint8_t* table) { return vld1q_u8(table); }
  static Vector And(Vector a, Vector b) { return vandq_u8(a, b); }
  static Vector EqualFolded(Vector text, Vector case_bit, Vector value) {
    return vceqq_u8(vorrq_u8(text, case_bit), value);
  }
  static Vector LookUp(Vector low, Vector high, Vector text) {
    return vandq_u8(vqtbl1q_u8(low, vandq_u8(text, vdupq_n_u8(0x0F))), vqtbl1q_u8(high, vshrq_n_u8(text, 4)));
  }
  // A mask with bits set for every byte that is not zero.
  static uint64_t NonZero(Vector v) {
    const uint8x16_t set = vtstq_u8(v, v);
    return vget_lane_u64(vreinterpret_u64_u8(vshrn_n_u16(vreinterpretq_u16_u8(set), 4)), 0);
  }
  static void Store(Vector v, uint8_t* out) { vst1q_u8(out, v); }
};
#define TRAWL_SIMD 1

#elif defined(__AVX2__)

struct Simd {
  static constexpr size_t kWidth = 32;
  static constexpr int kBitsPerByte = 1;
  using Vector = __m256i;

  static Vector Splat(unsigned char c) { return _mm256_set1_epi8(static_cast<char>(c)); }
  static Vector Load(const char* p) { return _mm256_loadu_si256(reinterpret_cast<const __m256i*>(p)); }
  static Vector LoadTable(const uint8_t* table) { return Load(reinterpret_cast<const char*>(table)); }
  static Vector And(Vector a, Vector b) { return _mm256_and_si256(a, b); }
  static Vector EqualFolded(Vector text, Vector case_bit, Vector value) {
    return _mm256_cmpeq_epi8(_mm256_or_si256(text, case_bit), value);
  }
  static Vector LookUp(Vector low, Vector high, Vector text) {
    const Vector half = Splat(0x0F);
    return _mm256_and_si256(_mm256_shuffle_epi8(low, _mm256_and_si256(text, half)),
                            _mm256_shuffle_epi8(high, _mm256_and_si256(_mm256_srli_epi16(text, 4), half)));
  }
  static uint64_t NonZero(Vector v) {
    return static_cast<uint32_t>(~_mm256_movemask_epi8(_mm256_cmpeq_epi8(v, _mm256_setzero_si256())));
  }
  static void Store(Vector v, uint8_t* out) { _mm256_storeu_si256(reinterpret_cast<__m256i*>(out), v); }
};
#define TRAWL_SIMD 1

#endif

#ifdef TRAWL_SIMD
// The position of the lowest hit, which is removed from the mask.
size_t TakeFirst(uint64_t* hits) {
  const auto at = static_cast<size_t>(std::countr_zero(*hits) / Simd::kBitsPerByte);
  *hits &= ~(((uint64_t{1} << Simd::kBitsPerByte) - 1) << (at * Simd::kBitsPerByte));
  return at;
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

LiteralFinder::LiteralFinder(std::string_view needle, bool ignore_case)
    : needle_(needle), ignore_case_(ignore_case) {
  if (ignore_case_) {
    for (char& c : needle_) c = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
  }
  // The two rarest bytes at different offsets; the same one twice if there is
  // only one.
  int best = std::numeric_limits<int>::max();
  int next = best;
  for (size_t i = 0; i < needle_.size(); ++i) {
    const int rank = Commonness(static_cast<unsigned char>(needle_[i]));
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
  if (needle_.empty()) return from <= haystack.size() ? from : npos;
  if (haystack.size() < needle_.size()) return npos;
  const ByteTest test1(static_cast<unsigned char>(needle_[first_]), ignore_case_);
  const ByteTest test2(static_cast<unsigned char>(needle_[second_]), ignore_case_);
  const auto value1 = Simd::Splat(test1.value);
  const auto case1 = Simd::Splat(test1.case_bit);
  const auto value2 = Simd::Splat(test2.value);
  const auto case2 = Simd::Splat(test2.case_bit);

  const char* const text = haystack.data();
  const size_t starts = haystack.size() - needle_.size() + 1;  // places a match can begin
  size_t i = from;
  // Reading kWidth bytes at offset first_ or second_ stays inside the text as
  // long as all kWidth starting places are valid ones.
  for (; i + Simd::kWidth <= starts; i += Simd::kWidth) {
    uint64_t hits = Simd::NonZero(Simd::And(Simd::EqualFolded(Simd::Load(text + i + first_), case1, value1),
                                            Simd::EqualFolded(Simd::Load(text + i + second_), case2, value2)));
    while (hits != 0) {
      const size_t at = i + TakeFirst(&hits);
      if (MatchesAt(text + at)) return at;
    }
  }
  return FindScalar(haystack, i);
#else
  return FindScalar(haystack, from);
#endif
}

MultiLiteralFinder::MultiLiteralFinder(std::vector<std::string> needles, bool ignore_case)
    : ignore_case_(ignore_case), shortest_(std::numeric_limits<size_t>::max()) {
  // Neighbours in sorted order share their first characters, so putting them
  // in the same bucket keeps the other buckets selective.
  std::sort(needles.begin(), needles.end());
  for (size_t i = 0; i < needles.size(); ++i) {
    std::string& needle = needles[i];
    const size_t bucket = i * kBuckets / needles.size();
    const auto bit = static_cast<uint8_t>(1u << bucket);
    for (size_t k = 0; k < kMinLength; ++k) {
      if (ignore_case) needle[k] = static_cast<char>(FoldAscii(static_cast<unsigned char>(needle[k])));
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
  std::array<Simd::Vector, kMinLength> low;
  std::array<Simd::Vector, kMinLength> high;
  for (size_t k = 0; k < kMinLength; ++k) {
    low[k] = Simd::LoadTable(low_[k].data());
    high[k] = Simd::LoadTable(high_[k].data());
  }
  const char* const text = haystack.data();
  size_t i = from;
  for (; i + Simd::kWidth + kMinLength - 1 <= haystack.size(); i += Simd::kWidth) {
    Simd::Vector buckets = Simd::LookUp(low[0], high[0], Simd::Load(text + i));
    buckets = Simd::And(buckets, Simd::LookUp(low[1], high[1], Simd::Load(text + i + 1)));
    buckets = Simd::And(buckets, Simd::LookUp(low[2], high[2], Simd::Load(text + i + 2)));
    uint64_t hits = Simd::NonZero(buckets);
    if (hits == 0) continue;
    std::array<uint8_t, Simd::kWidth> bucket_bits;
    Simd::Store(buckets, bucket_bits.data());
    while (hits != 0) {
      const size_t at = TakeFirst(&hits);
      if (AnyInBucketsMatches(bucket_bits[at], haystack.substr(i + at))) return i + at;
    }
  }
  return FindScalar(haystack, i);
#else
  return FindScalar(haystack, from);
#endif
}

}  // namespace trawl
