// Finding places where each of several bytes in a row belongs to a given set.
//
// "[0-9]{4}-[0-9]{2}" contains no fixed string worth looking for, but every
// match is four digits, a dash and two digits. That is a window of seven byte
// sets, and SIMD can look for it many times faster than a regex engine can.
#pragma once

#include <array>
#include <cstddef>
#include <cstdint>
#include <string_view>
#include <vector>

namespace trawl {

// A set of byte values. All bytes from 0x80 up are in or out together, because
// patterns are matched against UTF-8 and only the ASCII part is worth telling
// apart.
class ByteSet {
 public:
  constexpr ByteSet() = default;

  static ByteSet Of(unsigned char c);
  static ByteSet Any();  // everything but a newline, which nothing matches

  void Add(unsigned char c);
  void AddRange(unsigned char first, unsigned char last);
  void AddNonAscii() { non_ascii_ = true; }
  void Remove(unsigned char c);
  void Merge(const ByteSet& other);
  void Invert();
  // For each letter in the set, adds its other case.
  void FoldCase();

  bool Contains(unsigned char c) const { return c < 0x80 ? (ascii_[c / 64] >> (c % 64)) & 1 : non_ascii_; }
  bool has_non_ascii() const { return non_ascii_; }
  // The share of bytes in source code that belong to the set, from 0 to 1.
  double Frequency() const;

  bool operator==(const ByteSet&) const = default;

 private:
  std::array<uint64_t, 2> ascii_{};
  bool non_ascii_ = false;
};

using Window = std::vector<ByteSet>;

// The longest window kept; the rest of a longer one adds nothing.
inline constexpr size_t kMaxWindow = 64;

// An estimate of how many bytes in source code start a match of the window.
double Frequency(const Window& window);

class WindowFinder {
 public:
  explicit WindowFinder(Window window);

  // The first offset at or after `from` where the window matches.
  size_t Find(std::string_view haystack, size_t from = 0) const;
  size_t FindScalar(std::string_view haystack, size_t from = 0) const;

  static constexpr size_t npos = std::string_view::npos;

 private:
  // One position of the window, prepared for vector lookups. The tables hold
  // the set itself, or its complement if the set has bytes that are not ASCII:
  // eight bits per entry are just enough for the eight rows of ASCII.
  struct Probe {
    size_t offset = 0;
    bool inverted = false;
    std::array<uint8_t, 32> low{};
    std::array<uint8_t, 32> high{};
  };
  static constexpr size_t kProbes = 4;

  bool MatchesAt(const char* p) const;
  static Probe MakeProbe(size_t offset, ByteSet set);

  Window window_;
  std::vector<Probe> probes_;
};

}  // namespace trawl
