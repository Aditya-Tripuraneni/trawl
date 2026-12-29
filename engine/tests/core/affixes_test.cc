#include "core/affixes.h"

#include <ctime>
#include <string>

#include "absl/base/config.h"
#include "core/planner.h"
#include "gtest/gtest.h"

namespace trawl {
namespace {

Affixes Open(StringSet strings) {
  Affixes a = Affixes::Exactly(std::move(strings));
  a.Open();
  return a;
}

TEST(Affixes, OpeningTurnsStringsIntoOneQuery) {
  EXPECT_EQ(Open({"abcd"}).query.ToString(), "abc bcd");
  EXPECT_EQ(Open({"abc", "bcd"}).query.ToString(), "(abc|bcd)");
  EXPECT_EQ(Open({"abc", "wxyz"}).query.ToString(), "(abc|(wxy xyz))");
  EXPECT_EQ(Open({"wxyz", "abcd"}).query.ToString(), "((abc bcd)|(wxy xyz))");
  // Says nothing about texts with "ab".
  EXPECT_EQ(Open({"ab", "bcd"}).query.ToString(), "ALL");
  // Whatever has "abcd" has "abc" too.
  EXPECT_EQ(Open({"abc", "abcd"}).query.ToString(), "abc");
  // Four bytes, but just one trigram, which covers the other string.
  EXPECT_EQ(Open({"----", "---r"}).query.ToString(), "---");
  // Both have the same trigrams.
  EXPECT_EQ(Open({"abab", "baba"}).query.ToString(), "aba bab");
  EXPECT_EQ(Open({}).query.ToString(), "NONE");
}

TEST(Affixes, GivesUpOnTooManyStrings) {
  StringSet strings;
  for (char a = 'a'; a <= 'z'; ++a) {
    for (char b = 'a'; b <= 'z'; ++b) {
      for (char c = 'a'; c <= 'z'; ++c) strings.insert({a, b, c});
    }
  }
  EXPECT_EQ(Open(strings).query.ToString(), "ALL");
}

double CpuSeconds() {
  timespec t;
  clock_gettime(CLOCK_THREAD_CPUTIME_ID, &t);
  return static_cast<double>(t.tv_sec) + static_cast<double>(t.tv_nsec) / 1e9;
}

// Sanitizers make this many times slower.
#if defined(ABSL_HAVE_THREAD_SANITIZER) || defined(ABSL_HAVE_ADDRESS_SANITIZER)
constexpr double kMaxSeconds = 30;
#else
constexpr double kMaxSeconds = 5;
#endif

// Each of these once took about a second. The limit is far above what they need
// now, because emulators are slow, too.
TEST(Affixes, ManyClassesInARowAreQuickToAnalyse) {
  const double start = CpuSeconds();
  for (const std::string unit : {"[a-h]{3}", "[a-p][a-d]", "([a-h][a-h])+", "[a-h][a-h]", "[a-h]", "[a-h][i-p]"}) {
    std::string pattern;
    while (pattern.size() + unit.size() <= 4096) pattern += unit;
    for (int i = 0; i < 2; ++i) MakePlan(pattern, {});
  }
  EXPECT_LT(CpuSeconds() - start, kMaxSeconds);
}

}  // namespace
}  // namespace trawl
