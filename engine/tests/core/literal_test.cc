#include "core/literal.h"

#include <random>
#include <vector>

#include "gtest/gtest.h"

namespace trawl {
namespace {

TEST(Literal, FindsAtEveryAlignment) {
  for (const std::string needle : {"x", "xy", "needle", "a needle longer than a vector register, by some way"}) {
    const LiteralFinder finder(needle, false);
    for (size_t before = 0; before < 70; ++before) {
      for (size_t after : {0, 1, 15, 16, 17, 31, 32, 33, 64}) {
        const std::string text = std::string(before, '.') + needle + std::string(after, '.');
        ASSERT_EQ(finder.Find(text), before) << needle << " " << before << " " << after;
        ASSERT_EQ(finder.Find(text, before + 1), LiteralFinder::npos);
      }
    }
  }
}

TEST(Literal, IgnoresAsciiCaseOnly) {
  const LiteralFinder finder("a[z]", true);
  EXPECT_EQ(finder.Find("..A[Z].."), 2u);
  EXPECT_EQ(finder.Find("..a{z}.."), LiteralFinder::npos) << "'[' and '{' differ only in the case bit";
  EXPECT_EQ(LiteralFinder("@", true).Find("`"), LiteralFinder::npos);
  EXPECT_EQ(LiteralFinder("Hello", false).Find("hello"), LiteralFinder::npos);
}

TEST(Literal, SimdMatchesScalar) {
  std::mt19937 rng(5);
  const std::string alphabet = "aAbB[{@`\n\xC3";
  for (int round = 0; round < 40000; ++round) {
    // Exact-size heap buffers let AddressSanitizer see any overrun.
    std::vector<char> text(rng() % 150);
    for (char& c : text) c = alphabet[rng() % alphabet.size()];
    std::string needle(1 + rng() % 5, ' ');
    for (char& c : needle) c = alphabet[rng() % alphabet.size()];
    const LiteralFinder finder(needle, rng() % 2);
    const std::string_view haystack(text.data(), text.size());
    for (size_t from = 0; from <= text.size();) {
      const size_t want = finder.FindScalar(haystack, from);
      ASSERT_EQ(finder.Find(haystack, from), want);
      if (want == LiteralFinder::npos) break;
      from = want + 1;
    }
  }
}

}  // namespace
}  // namespace trawl
