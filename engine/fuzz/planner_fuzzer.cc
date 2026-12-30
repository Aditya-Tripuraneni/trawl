// Prepares searches for long and deeply nested patterns, on a thread with as
// little stack as a shard's workers have on macOS. Whatever the pattern, that
// must neither overflow the stack nor take long: a crash takes the shard down,
// and the query server then sends the same pattern to the next replica.
//
// What the plans say is checked by search_fuzzer.cc, with short patterns.
//
// Sanitizers make stack frames several times larger, so build this one without
// them to learn whether the real stack is large enough. run.sh does that.

#include <fuzzer/FuzzedDataProvider.h>
#include <pthread.h>
#include <signal.h>
#include <time.h>

#include <algorithm>
#include <array>
#include <cstdio>
#include <cstdlib>
#include <string>
#include <string_view>
#include <vector>

#include "absl/strings/escaping.h"
#include "core/matcher.h"
#include "core/searcher.h"

namespace {

#if defined(__has_feature)
#if __has_feature(address_sanitizer) || __has_feature(thread_sanitizer)
#define TRAWL_LARGE_FRAMES 1
#endif
#endif

#ifdef TRAWL_LARGE_FRAMES
constexpr size_t kStackBytes = 4 << 20;
constexpr double kMaxSeconds = 20;
#else
constexpr size_t kStackBytes = 512 << 10;
constexpr double kMaxSeconds = 2;
#endif

constexpr auto kOpeners = std::to_array<std::string_view>(
    {"(", "(?:", "(?i:", "(?s-i:", "(?U:", "(a|", "(?:a|", "(b", "(?:[a-c]", "(^|", "(\\b", "(|", "(x?"});
constexpr auto kClosers =
    std::to_array<std::string_view>({")", ")*", ")+", ")?", "){2}", "){0,1}", ")*?", "|c)", "c)", "$)", "|)", ")\\b"});
constexpr auto kPieces = std::to_array<std::string_view>(
    {"needle", "|",    "[a-z]",       "[^\\n]", ".",         ".*",     "\\w+", "\\b",   "^",   "$",    "(?i)",
     "(?m)",   "a{3}", "[[:alpha:]]", "\\pL",   "\\Qa.b\\E", "\u212a", "k",    "x{02}", "\\C", "[^a]", "abc|bcd"});

template <size_t N>
std::string_view Pick(FuzzedDataProvider& input, const std::array<std::string_view, N>& from) {
  return from[input.ConsumeIntegralInRange<size_t>(0, N - 1)];
}

// Random bytes hardly ever have as many ")" as "(", so the groups are made here.
std::string MakePattern(FuzzedDataProvider& input) {
  std::string pattern;
  size_t open = 0;
  const auto repeat = [&](std::string_view piece, size_t times) {
    for (size_t i = 0; i < times && pattern.size() <= trawl::kMaxPatternBytes; ++i) pattern += piece;
    return times;
  };
  while (input.remaining_bytes() > 0 && pattern.size() <= trawl::kMaxPatternBytes) {
    switch (input.ConsumeIntegralInRange<int>(0, 4)) {
      case 0:
        open += repeat(Pick(input, kOpeners), input.ConsumeIntegralInRange<size_t>(1, 1000));
        break;
      case 1:
        open -= repeat(Pick(input, kClosers), input.ConsumeIntegralInRange<size_t>(0, open));
        break;
      case 2:
        repeat(Pick(input, kPieces), 1);
        break;
      case 3:
        repeat(Pick(input, kPieces), input.ConsumeIntegralInRange<size_t>(1, 1000));
        break;
      default:
        pattern += input.ConsumeRandomLengthString(40);
    }
  }
  // Too long is refused at once, so what is left over is cut off. The groups
  // still open then need room to be closed.
  const std::string_view closer = Pick(input, kClosers);
  open = std::min(open, trawl::kMaxPatternBytes / (closer.size() + 1));
  pattern.resize(std::min(pattern.size(), trawl::kMaxPatternBytes - open * closer.size()));
  for (size_t i = 0; i < open; ++i) pattern += closer;
  return pattern;
}

double CpuSeconds() {
  timespec t;
  clock_gettime(CLOCK_THREAD_CPUTIME_ID, &t);
  return static_cast<double>(t.tv_sec) + static_cast<double>(t.tv_nsec) * 1e-9;
}

void* Prepare(void* arg) {
  const auto& options = *static_cast<const trawl::SearchOptions*>(arg);
  // libFuzzer's signal handler saves the input. After a stack overflow it can
  // only run on a stack of its own, which every thread has to ask for.
  static std::vector<char> spare(256 << 10);
  stack_t signals{};  // systems disagree about the order of its members
  signals.ss_sp = spare.data();
  signals.ss_size = spare.size();
  if (sigaltstack(&signals, nullptr) != 0) std::abort();

  const double start = CpuSeconds();
  if (auto matcher = trawl::LineMatcher::Create(options); matcher.ok()) {
    trawl::MatchWork work;
    (*matcher)->ForEachLine("needle in a haystack\nabcabcabc\n", false, work, [](size_t, size_t) { return true; });
  }
  const double seconds = CpuSeconds() - start;
  if (seconds > kMaxSeconds) {
    std::fprintf(stderr, "SLOW: %.1f s of processor time for \"%s\"\n", seconds,
                 absl::CHexEscape(options.pattern).c_str());
    std::abort();
  }
  return nullptr;
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
  FuzzedDataProvider input(data, size);
  trawl::SearchOptions options;
  options.ignore_case = input.ConsumeBool();
  options.pattern = MakePattern(input);

  pthread_attr_t attributes;
  pthread_t thread;
  if (pthread_attr_init(&attributes) != 0 || pthread_attr_setstacksize(&attributes, kStackBytes) != 0 ||
      pthread_create(&thread, &attributes, Prepare, &options) != 0) {
    std::abort();
  }
  pthread_join(thread, nullptr);
  pthread_attr_destroy(&attributes);
  return 0;
}
