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
  static constexpr int kBitsPerByte = 4;
  using Vector = uint8x16_t;
  static Vector Splat(unsigned char c) { return vdupq_n_u8(c); }
  // Four set bits for every position where both bytes agree.
  static uint64_t BothMatch(const char* p, Vector v1, Vector case1, const char* q, Vector v2, Vector case2) {
    const Vector a = vceqq_u8(vorrq_u8(vld1q_u8(reinterpret_cast<const uint8_t*>(p)), case1), v1);
    const Vector b = vceqq_u8(vorrq_u8(vld1q_u8(reinterpret_cast<const uint8_t*>(q)), case2), v2);
    return vget_lane_u64(vreinterpret_u64_u8(vshrn_n_u16(vreinterpretq_u16_u8(vandq_u8(a, b)), 4)), 0);
  }
};
#define TRAWL_SIMD 1

#elif defined(__AVX2__)

struct Simd {
  static constexpr size_t kWidth = 32;
  static constexpr int kBitsPerByte = 1;
  using Vector = __m256i;
  static Vector Splat(unsigned char c) { return _mm256_set1_epi8(static_cast<char>(c)); }
  static uint64_t BothMatch(const char* p, Vector v1, Vector case1, const char* q, Vector v2, Vector case2) {
    const Vector a = _mm256_cmpeq_epi8(
        _mm256_or_si256(_mm256_loadu_si256(reinterpret_cast<const __m256i*>(p)), case1), v1);
    const Vector b = _mm256_cmpeq_epi8(
        _mm256_or_si256(_mm256_loadu_si256(reinterpret_cast<const __m256i*>(q)), case2), v2);
    return static_cast<uint32_t>(_mm256_movemask_epi8(_mm256_and_si256(a, b)));
  }
};
#define TRAWL_SIMD 1

#endif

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

bool LiteralFinder::MatchesAt(const char* p) const {
  if (!ignore_case_) return std::memcmp(p, needle_.data(), needle_.size()) == 0;
  for (size_t i = 0; i < needle_.size(); ++i) {
    if (FoldAscii(static_cast<unsigned char>(p[i])) != static_cast<unsigned char>(needle_[i])) return false;
  }
  return true;
}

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
    uint64_t hits = Simd::BothMatch(text + i + first_, value1, case1, text + i + second_, value2, case2);
    while (hits != 0) {
      const auto at = static_cast<size_t>(std::countr_zero(hits) / Simd::kBitsPerByte);
      if (MatchesAt(text + i + at)) return i + at;
      hits &= ~(((uint64_t{1} << Simd::kBitsPerByte) - 1) << (at * Simd::kBitsPerByte));
    }
  }
  return FindScalar(haystack, i);
#else
  return FindScalar(haystack, from);
#endif
}

}  // namespace trawl
