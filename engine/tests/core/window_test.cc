#include "core/window.h"

#include <random>
#include <vector>

#include "gtest/gtest.h"

namespace trawl {
namespace {

ByteSet Range(unsigned char first, unsigned char last) {
  ByteSet s;
  s.AddRange(first, last);
  return s;
}

TEST(ByteSet, Basics) {
  ByteSet s = Range('a', 'c');
  EXPECT_TRUE(s.Contains('b'));
  EXPECT_FALSE(s.Contains('B'));
  s.FoldCase();
  EXPECT_TRUE(s.Contains('B'));
  EXPECT_FALSE(s.Contains(0xC3));
  s.Invert();
  EXPECT_FALSE(s.Contains('B'));
  EXPECT_TRUE(s.Contains(0xC3));
  EXPECT_FALSE(ByteSet::Any().Contains('\n'));
  EXPECT_NEAR(ByteSet::Any().Frequency(), 0.97, 0.02);
}

TEST(Window, FindsADate) {
  const ByteSet digit = Range('0', '9');
  const ByteSet dash = ByteSet::Of('-');
  const WindowFinder finder({digit, digit, digit, digit, dash, digit, digit});
  EXPECT_EQ(finder.Find("on 2026-1-1 and then on 2026-12-27, a Sunday, it was done"), 24u);
  EXPECT_EQ(finder.Find("202-12"), WindowFinder::npos);
}

TEST(Window, SimdMatchesScalar) {
  std::mt19937 rng(7);
  const std::string alphabet = "aZ09-~\x7F\x80\xFF\n\x01@";
  for (int round = 0; round < 20000; ++round) {
    std::vector<char> text(rng() % 200);
    for (char& c : text) c = alphabet[rng() % alphabet.size()];
    Window window(1 + rng() % (round % 10 == 0 ? 40 : 6));
    for (ByteSet& set : window) {
      for (size_t n = 1 + rng() % 4; n > 0; --n) set.Add(static_cast<unsigned char>(alphabet[rng() % alphabet.size()]));
      if (rng() % 3 == 0) set.Invert();
    }
    const WindowFinder finder(window);
    const std::string_view haystack(text.data(), text.size());
    for (size_t from = 0; from <= text.size();) {
      const size_t want = finder.FindScalar(haystack, from);
      ASSERT_EQ(finder.Find(haystack, from), want);
      if (want == WindowFinder::npos) break;
      from = want + 1;
    }
  }
}

}  // namespace
}  // namespace trawl
