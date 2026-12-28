// The few vector operations the finders need, for NEON and AVX2. Without either,
// TRAWL_SIMD is not defined and the finders fall back to plain loops.
#pragma once

#include <bit>
#include <cstddef>
#include <cstdint>

#if defined(__ARM_NEON)
#include <arm_neon.h>
#elif defined(__AVX2__)
#include <immintrin.h>
#endif

namespace trawl {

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
  static Vector IsZero(Vector v) { return vceqzq_u8(v); }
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
  static Vector IsZero(Vector v) { return _mm256_cmpeq_epi8(v, _mm256_setzero_si256()); }
  static uint64_t NonZero(Vector v) {
    return static_cast<uint32_t>(~_mm256_movemask_epi8(_mm256_cmpeq_epi8(v, _mm256_setzero_si256())));
  }
  static void Store(Vector v, uint8_t* out) { _mm256_storeu_si256(reinterpret_cast<__m256i*>(out), v); }
};
#define TRAWL_SIMD 1

#endif

#ifdef TRAWL_SIMD
// The position of the lowest hit, which is removed from the mask.
inline size_t TakeFirst(uint64_t* hits) {
  const auto at = static_cast<size_t>(std::countr_zero(*hits) / Simd::kBitsPerByte);
  *hits &= ~(((uint64_t{1} << Simd::kBitsPerByte) - 1) << (at * Simd::kBitsPerByte));
  return at;
}
#endif

}  // namespace trawl
