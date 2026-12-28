// The few vector operations the finders need, for NEON and AVX2.
//
// Every 64-bit Arm processor has NEON. Not every x86 processor has AVX2, so it
// is only used where HasSimd() finds it, and only functions marked TRAWL_SIMD
// are compiled for it. Compiling whole files for AVX2 would not be safe: that
// would include inline functions from headers, and the linker may pick those
// copies for the entire program.
//
// On other processors TRAWL_SIMD is not defined, and the finders fall back to
// plain loops.
#pragma once

#include <bit>
#include <cstddef>
#include <cstdint>

#if defined(__aarch64__)
#include <arm_neon.h>
#elif defined(__x86_64__)
#include <immintrin.h>
#endif

namespace trawl {

#if defined(__aarch64__)

#define TRAWL_SIMD
constexpr bool HasSimd() { return true; }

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

#elif defined(__x86_64__)

#define TRAWL_SIMD __attribute__((target("avx2")))
// Reads a flag that is set once, when the program starts.
inline bool HasSimd() { return __builtin_cpu_supports("avx2"); }

struct Simd {
  static constexpr size_t kWidth = 32;
  static constexpr int kBitsPerByte = 1;
  using Vector = __m256i;

  TRAWL_SIMD static Vector Splat(unsigned char c) { return _mm256_set1_epi8(static_cast<char>(c)); }
  TRAWL_SIMD static Vector Load(const char* p) { return _mm256_loadu_si256(reinterpret_cast<const __m256i*>(p)); }
  TRAWL_SIMD static Vector LoadTable(const uint8_t* table) { return Load(reinterpret_cast<const char*>(table)); }
  TRAWL_SIMD static Vector And(Vector a, Vector b) { return _mm256_and_si256(a, b); }
  TRAWL_SIMD static Vector EqualFolded(Vector text, Vector case_bit, Vector value) {
    return _mm256_cmpeq_epi8(_mm256_or_si256(text, case_bit), value);
  }
  TRAWL_SIMD static Vector LookUp(Vector low, Vector high, Vector text) {
    const Vector half = Splat(0x0F);
    return _mm256_and_si256(_mm256_shuffle_epi8(low, _mm256_and_si256(text, half)),
                            _mm256_shuffle_epi8(high, _mm256_and_si256(_mm256_srli_epi16(text, 4), half)));
  }
  TRAWL_SIMD static Vector IsZero(Vector v) { return _mm256_cmpeq_epi8(v, _mm256_setzero_si256()); }
  TRAWL_SIMD static uint64_t NonZero(Vector v) {
    return static_cast<uint32_t>(~_mm256_movemask_epi8(_mm256_cmpeq_epi8(v, _mm256_setzero_si256())));
  }
  TRAWL_SIMD static void Store(Vector v, uint8_t* out) { _mm256_storeu_si256(reinterpret_cast<__m256i*>(out), v); }
};

#else

constexpr bool HasSimd() { return false; }

#endif

#ifdef TRAWL_SIMD
// The position of the lowest hit, which is removed from the mask.
inline size_t TakeFirst(uint64_t* hits) {
  const auto at = static_cast<size_t>(std::countr_zero(*hits) / Simd::kBitsPerByte);
  *hits &= ~(((uint64_t{1} << Simd::kBitsPerByte) - 1) << (at * Simd::kBitsPerByte));
  return at;
}

// How far a search with whole vectors got.
struct Progress {
  bool found;
  size_t at;  // the match, or else the first place still to be looked at
};
#endif

}  // namespace trawl
