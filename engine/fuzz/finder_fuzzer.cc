// Compares the finders, which use SIMD, with the obvious way to find the same
// things. The haystack is copied so that nothing readable follows it.

#include <fuzzer/FuzzedDataProvider.h>

#include <algorithm>
#include <array>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <memory>
#include <string>
#include <string_view>
#include <vector>

#include "core/literal.h"
#include "core/window.h"

namespace {

void Require(bool condition, const char* what) {
  if (condition) return;
  std::fprintf(stderr, "WRONG: %s\n", what);
  std::abort();
}

char Lower(char c) { return c >= 'A' && c <= 'Z' ? static_cast<char>(c + 0x20) : c; }

std::string Lower(std::string s) {
  std::transform(s.begin(), s.end(), s.begin(), [](char c) { return Lower(c); });
  return s;
}

// Checks every answer that a finder gives while walking through the haystack.
// matches(i) says whether there is a match at i.
template <typename Finder, typename Matches>
void Compare(const Finder& finder, std::string_view haystack, size_t from, Matches matches) {
  while (from <= haystack.size()) {
    size_t want = from;
    while (want < haystack.size() && !matches(want)) ++want;
    if (want >= haystack.size()) want = std::string_view::npos;
    Require(finder.Find(haystack, from) == want, "Find()");
    Require(finder.FindScalar(haystack, from) == want, "FindScalar()");
    if (want == std::string_view::npos) return;
    from = want + 1;
  }
}

// A needle, often cut from the haystack so that it is found, and then perhaps
// changed a little so that it nearly is.
std::string Needle(FuzzedDataProvider& input, std::string_view haystack, size_t min, size_t max) {
  std::string needle;
  if (haystack.size() > min && input.ConsumeIntegralInRange(0, 3) != 0) {
    const size_t at = input.ConsumeIntegralInRange<size_t>(0, haystack.size() - min);
    needle = haystack.substr(at, input.ConsumeIntegralInRange<size_t>(min, max));
    if (input.ConsumeBool()) {
      const size_t i = input.ConsumeIntegralInRange<size_t>(0, needle.size() - 1);
      needle[i] = static_cast<char>(needle[i] ^ (1 << input.ConsumeIntegralInRange(0, 7)));
    }
  } else {
    needle = input.ConsumeBytesAsString(input.ConsumeIntegralInRange<size_t>(min, max));
  }
  needle.resize(std::max(needle.size(), min), 'x');
  return needle;
}

void CheckLiterals(FuzzedDataProvider& input, std::string_view haystack, size_t from) {
  const bool ignore_case = input.ConsumeBool();
  const std::string folded = Lower(std::string(haystack));
  const std::string_view text = ignore_case ? std::string_view(folded) : haystack;
  const auto fold = [&](const std::string& s) { return ignore_case ? Lower(s) : s; };

  const std::string needle = Needle(input, haystack, 1, 40);
  Compare(trawl::LiteralFinder(needle, ignore_case), haystack, from,
          [&, want = fold(needle)](size_t i) { return text.substr(i).starts_with(want); });

  std::vector<std::string> needles;
  std::vector<std::string> wanted;
  const size_t count = input.ConsumeIntegralInRange<size_t>(1, 40);
  while (needles.size() < count) {
    needles.push_back(Needle(input, haystack, trawl::MultiLiteralFinder::kMinLength, 12));
    wanted.push_back(fold(needles.back()));
  }
  Compare(trawl::MultiLiteralFinder(needles, ignore_case), haystack, from, [&](size_t i) {
    return std::any_of(wanted.begin(), wanted.end(), [&](const auto& w) { return text.substr(i).starts_with(w); });
  });
}

void CheckWindow(FuzzedDataProvider& input, std::string_view haystack, size_t from) {
  trawl::Window window(input.ConsumeIntegralInRange<size_t>(1, trawl::kMaxWindow));
  std::vector<std::array<bool, 256>> sets(window.size());  // the same without tricks
  for (size_t i = 0; i < window.size(); ++i) {
    // By default nearly anything goes, or long windows would never be found.
    const auto kind = input.ConsumeIntegralInRange<int>(0, 5);
    const auto a = input.ConsumeIntegral<uint8_t>();
    const auto b = input.ConsumeIntegral<uint8_t>();
    std::array<bool, 256>& set = sets[i];
    if (kind <= 2) {
      window[i] = trawl::ByteSet::Any();
      set.fill(true);
      set['\n'] = false;
    }
    if (kind >= 1) {
      window[i].AddRange(std::min(a, b), std::max(a, b));
      for (int c = std::min(a, b); c <= std::max(a, b); ++c) set[static_cast<size_t>(c)] = true;
    }
    if (kind == 4) {
      window[i].FoldCase();
      for (size_t c = 'a'; c <= 'z'; ++c) set[c] = set[c - 0x20] = set[c] || set[c - 0x20];
    }
    // Bytes that are not ASCII are all in or all out.
    std::fill(set.begin() + 0x80, set.end(), std::find(set.begin() + 0x80, set.end(), true) != set.end());
    if (kind == 5) {
      window[i].Invert();
      for (bool& in : set) in = !in;
    }
  }
  Compare(trawl::WindowFinder(window), haystack, from, [&](size_t i) {
    if (haystack.size() - i < sets.size()) return false;
    for (size_t k = 0; k < sets.size(); ++k) {
      if (!sets[k][static_cast<unsigned char>(haystack[i + k])]) return false;
    }
    return true;
  });
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
  FuzzedDataProvider input(data, size);
  const std::string bytes = input.ConsumeRandomLengthString(400);
  const std::unique_ptr<char[]> copy(new char[bytes.size()]);
  std::copy(bytes.begin(), bytes.end(), copy.get());
  const std::string_view haystack(copy.get(), bytes.size());
  const size_t from = input.ConsumeIntegralInRange<size_t>(0, haystack.size());
  if (input.ConsumeBool()) {
    CheckLiterals(input, haystack, from);
  } else {
    CheckWindow(input, haystack, from);
  }
  return 0;
}
