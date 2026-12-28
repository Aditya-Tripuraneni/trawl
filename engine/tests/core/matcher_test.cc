#include "core/matcher.h"

#include <pthread.h>

#include <string>

#include "gtest/gtest.h"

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

}  // namespace
}  // namespace trawl
