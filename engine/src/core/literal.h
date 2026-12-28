// Finding a fixed string quickly.
#pragma once

#include <cstddef>
#include <string>
#include <string_view>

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
  size_t first_ = 0;   // offsets of the two bytes to look for
  size_t second_ = 0;
};

}  // namespace trawl
