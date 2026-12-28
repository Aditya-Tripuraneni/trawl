// Finding fixed strings quickly.
#pragma once

#include <array>
#include <cstddef>
#include <cstdint>
#include <string>
#include <string_view>
#include <vector>

namespace trawl {

// Looks for one string, optionally ignoring ASCII case.
//
// Compares two well-chosen bytes of the string against 16 or 32 positions at a
// time, and checks the full string only where both agree. The bytes are the
// two that are rarest in source code, so false alarms are few.
class LiteralFinder {
 public:
  LiteralFinder(std::string_view needle, bool ignore_case);

  // The offset of the first occurrence at or after `from`, or npos.
  size_t Find(std::string_view haystack, size_t from = 0) const;
  // The same without SIMD; the reference the tests compare against.
  size_t FindScalar(std::string_view haystack, size_t from = 0) const;

  size_t size() const { return needle_.size(); }

  static constexpr size_t npos = std::string_view::npos;

 private:
  bool MatchesAt(const char* p) const;

  std::string needle_;  // lower case if ignoring case
  bool ignore_case_;
  size_t first_ = 0;  // offsets of the two bytes to look for
  size_t second_ = 0;
};

// Looks for many strings at once.
//
// This is the "Teddy" algorithm from Intel's Hyperscan. The strings are dealt
// into eight buckets, one per bit of a byte. For each of the first three
// characters, two 16-entry tables indexed by the low and high half of a text
// byte say which buckets that byte could belong to. A table lookup is one
// instruction for a whole vector, so ANDing six of them finds, for every
// position, the buckets worth checking.
class MultiLiteralFinder {
 public:
  static constexpr size_t kMinLength = 3;

  // Every string must be at least kMinLength bytes long.
  MultiLiteralFinder(std::vector<std::string> needles, bool ignore_case);

  // The first offset at or after `from` where any of the strings occurs.
  size_t Find(std::string_view haystack, size_t from = 0) const;
  size_t FindScalar(std::string_view haystack, size_t from = 0) const;

  static constexpr size_t npos = std::string_view::npos;

 private:
  static constexpr size_t kBuckets = 8;
  // Which buckets a half byte may belong to, repeated to fill 32 bytes.
  using Table = std::array<uint8_t, 32>;

  bool AnyInBucketsMatches(uint8_t buckets, std::string_view rest) const;

  std::array<std::vector<std::string>, kBuckets> buckets_;
  bool ignore_case_;
  std::array<Table, kMinLength> low_{};
  std::array<Table, kMinLength> high_{};
  size_t shortest_;
};

}  // namespace trawl
