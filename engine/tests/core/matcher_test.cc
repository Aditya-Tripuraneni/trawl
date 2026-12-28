#include "core/matcher.h"

#include <pthread.h>

#include <string>
#include <vector>

#include "core/planner.h"
#include "gtest/gtest.h"
#include "re2/re2.h"

namespace trawl {
namespace {

// Runs on a thread with as little stack as a std::thread has on macOS. On Linux
// it is usually 8 MiB, and so is that of the main thread, which would hide the
// problem.
void RunOnSmallStack(void (*run)()) {
  constexpr size_t kStackBytes = 512 << 10;
  pthread_attr_t attributes;
  ASSERT_EQ(pthread_attr_init(&attributes), 0);
  ASSERT_EQ(pthread_attr_setstacksize(&attributes, kStackBytes), 0);
  pthread_t thread;
  const auto body = [](void* argument) -> void* {
    reinterpret_cast<void (*)()>(argument)();
    return nullptr;
  };
  ASSERT_EQ(pthread_create(&thread, &attributes, body, reinterpret_cast<void*>(run)), 0);
  ASSERT_EQ(pthread_join(thread, nullptr), 0);
  ASSERT_EQ(pthread_attr_destroy(&attributes), 0);
}

// The planner is recursive. A pattern that used up the stack would end the
// shard, and then the other replicas that the search is sent to.
TEST(LineMatcher, SurvivesDeeplyNestedPatterns) {
  RunOnSmallStack([] {
    for (const std::string open : {"(", "(?i:", "(?:a|", "(a|b"}) {
      for (size_t depth = 1; depth <= 1000; depth += depth < 100 ? 1 : 50) {
        SearchOptions options;
        for (size_t i = 0; i < depth; ++i) options.pattern += open;
        options.pattern += "needle" + std::string(depth, ')');
        if (options.pattern.size() > kMaxPatternBytes) break;
        const auto matcher = LineMatcher::Create(options);
        ASSERT_TRUE(matcher.ok()) << matcher.status();
        EXPECT_TRUE((*matcher)->FindInLine("a needle").has_value()) << options.pattern;
      }
    }
  });
}

// Planning can take far longer than compiling the pattern.
TEST(LineMatcher, ClonesShareThePlan) {
  for (const char* pattern : {"needle", "foo|needle", "[a-z]{4}le", "n.*le", "[0-9]"}) {
    SearchOptions options;
    options.pattern = pattern;
    options.ignore_case = true;
    const auto matcher = LineMatcher::Create(options);
    ASSERT_TRUE(matcher.ok()) << matcher.status();
    const auto clone = (*matcher)->Clone();
    EXPECT_EQ(&clone->plan(), &(*matcher)->plan()) << pattern;
    for (const char* line : {"a needle", "A NEEDLE", "nothing", "7"}) {
      EXPECT_EQ(clone->FindInLine(line), (*matcher)->FindInLine(line)) << pattern << " in " << line;
    }
  }
}

Strategy Choose(const char* pattern, bool simd = true) { return ChooseStrategy(MakePlan(pattern, {}), simd); }

TEST(ChooseStrategy, RunsRe2AloneOnlyIfNothingElseWorks) {
  EXPECT_EQ(Choose("kfree"), Strategy::kLiteral);
  EXPECT_EQ(Choose("kfree\\(\\w+\\)"), Strategy::kLiteralFirst);
  EXPECT_EQ(Choose("[a-z0-9._/-]+"), Strategy::kWindow);
  // Most lines have this window, and still it is no worse than RE2 by itself,
  // which has to stop at the same lines.
  EXPECT_EQ(Choose("[:*]([^:?/]+)"), Strategy::kWindowFirst);
  EXPECT_EQ(Choose("x*"), Strategy::kWholeText);
  EXPECT_EQ(Choose("\\Ax*"), Strategy::kLineByLine);
  EXPECT_EQ(Choose("\\A.*kfree"), Strategy::kLiteralFirst);
}

TEST(ChooseStrategy, SeveralLiteralsNeedSimd) {
  EXPECT_EQ(Choose("(kmalloc|kzalloc|vmalloc)\\(", /*simd=*/true), Strategy::kLiteralFirst);
  EXPECT_NE(Choose("(kmalloc|kzalloc|vmalloc)\\(", /*simd=*/false), Strategy::kLiteralFirst);
  EXPECT_EQ(Choose("kfree\\(\\w+\\)", /*simd=*/false), Strategy::kLiteralFirst);
}

// A finder that stops at every line for nothing is given up after a while. No
// line may be lost or reported twice where that happens.
TEST(LineMatcher, GivingUpAFinderLosesNoLines) {
  for (const std::string pattern : {"[a-z] [0-9]+;$", "\\A[a-z] [0-9]+;$"}) {
    SearchOptions options;
    options.pattern = pattern;
    const auto matcher = LineMatcher::Create(options);
    ASSERT_TRUE(matcher.ok()) << matcher.status();
    const RE2 alone(pattern);
    std::string text;
    std::vector<size_t> want;
    for (size_t i = 0; i < 1000; ++i) {
      // Every other line matches, so that no line can be skipped unnoticed.
      // The others have all that a finder can look for, but not at the end.
      const std::string line = i % 2 == 0 ? "x 12; x" : "x 12;";
      if (RE2::PartialMatch(line, alone)) want.push_back(text.size());
      text += line + "\n";
    }
    ASSERT_EQ(want.size(), 500u);
    std::vector<size_t> got;
    MatchWork work;
    (*matcher)->ForEachLine(text, /*exotic=*/false, work, [&](size_t begin, size_t) {
      got.push_back(begin);
      return true;
    });
    EXPECT_EQ(got, want) << pattern;
  }
}

}  // namespace
}  // namespace trawl
