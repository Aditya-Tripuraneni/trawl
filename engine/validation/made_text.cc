#include "made_text.h"

#include <algorithm>
#include <functional>
#include <random>
#include <string>
#include <utility>

#include "absl/strings/ascii.h"
#include "absl/strings/str_cat.h"
#include "core/matcher.h"
#include "plan_check.h"

namespace trawl::validation {
namespace {

// LineMatcher gives up on a finder after one miss in 128 bytes, but not within
// the first 2 KiB. Lines of up to some 80 bytes get it there.
constexpr size_t kLines = 240;
constexpr size_t kMissesFirst = 140;  // lines before the first of `matching`
constexpr size_t kMaxBytes = 32 << 10;
constexpr size_t kMaxInserted = 256;  // longer lines are not strewn in

class Maker {
 public:
  Maker(const Plan& plan, uint64_t seed) : plan_(plan), random_(seed) {}

  std::string Text(const std::vector<std::string_view>& matching) {
    std::string text;
    for (size_t i = 0; i < kLines && text.size() < kMaxBytes; ++i) {
      if (i >= kMissesFirst && !matching.empty() && Chance(4)) {
        const std::string_view line = matching[Below(matching.size())];
        if (line.size() <= kMaxInserted) absl::StrAppend(&text, line);
      } else {
        absl::StrAppend(&text, Line());
      }
      text += '\n';
    }
    if (Chance(2)) text.pop_back();  // the last line may lack its newline
    return text;
  }

 private:
  size_t Below(size_t n) { return std::uniform_int_distribution<size_t>(0, n - 1)(random_); }
  bool Chance(size_t one_in) { return Below(one_in) == 0; }

  std::string Line() {
    std::string line = Filler();
    for (size_t parts = Chance(4) ? 2 : 1; parts > 0; --parts) {
      std::string part = Chance(2) || plan_.literals.empty() ? FromWindow() : FromLiteral();
      // One wrong byte, so that it does not fit any more.
      if (!part.empty() && Chance(6)) part[Below(part.size())] = AnyByte();
      absl::StrAppend(&line, part, Filler());
    }
    return line;
  }

  std::string FromLiteral() {
    const std::vector<std::string>& any_of = plan_.literals.any_of;
    std::string s = any_of[Below(any_of.size())];
    if (plan_.literals.ignore_case) {
      for (char& c : s) c = Chance(2) ? absl::ascii_toupper(c) : absl::ascii_tolower(c);
    }
    return s;
  }

  std::string FromWindow() {
    std::string out;
    for (const ByteSet& set : plan_.window.window) {
      const auto start = static_cast<unsigned char>(Below(256));
      unsigned char c = start;
      while (!set.Contains(c) && ++c != start) {
      }
      if (!set.Contains(c)) return "";  // the pattern matches nothing
      out += static_cast<char>(c);
    }
    return out;
  }

  // Mostly short, and often something that decides about a word boundary.
  std::string Filler() {
    std::string out;
    while (!Chance(2) && out.size() < 8) out += "a_9 -.\tZ"[Below(8)];
    return out;
  }

  char AnyByte() {
    const auto c = static_cast<char>(Below(256));
    return c == '\n' ? ' ' : c;
  }

  const Plan& plan_;
  std::mt19937_64 random_;
};

Disagreement About(std::string_view line, uint32_t number, std::string_view what) {
  return {
      .what = absl::StrCat("on text made from the plan: ", what), .doc = 0, .line = number, .text = std::string(line)};
}

}  // namespace

MadeTextResult CheckOnMadeText(const Plan& plan, const SearchOptions& options, const RE2& re,
                               const std::vector<std::string_view>& matching) {
  MadeTextResult result;
  if (plan.literals.empty() && plan.window.window.empty()) return result;  // no shortcut to mislead
  // Seeded by the pattern, so that a failure can be repeated.
  const std::string text = Maker(plan, std::hash<std::string>()(options.pattern)).Text(matching);
  const bool exotic = plan.folds_case && HasExoticLetter(text);

  const auto matcher = LineMatcher::Create(options);
  if (!matcher.ok()) {
    result.wrong_answer = About("", 0, matcher.status().ToString());
    return result;
  }
  std::vector<std::pair<size_t, size_t>> found;
  MatchWork work;
  (*matcher)->ForEachLine(text, exotic, work, [&](size_t begin, size_t end) {
    found.emplace_back(begin, end);
    return true;
  });

  auto next = found.begin();
  uint32_t number = 0;
  size_t misses = 0;
  for (size_t begin = 0; begin < text.size();) {
    ++number;
    const size_t end = std::min(text.find('\n', begin), text.size());
    const std::string_view line = std::string_view(text).substr(begin, end - begin);
    const bool matches = re.Match(line, 0, line.size(), RE2::UNANCHORED, nullptr, 0);
    const bool is_found = next != found.end() && *next == std::pair(begin, end);
    if (is_found) ++next;
    if (matches != is_found && !result.wrong_answer) {
      result.wrong_answer = About(line, number, matches ? "a matching line is missing" : "a line that does not match");
    }
    if (!matches && !HasExoticLetter(line) && FitsSomewhere(plan.window.window, line)) {
      ++misses;
      if (plan.window.is_match && !plan.window.window.empty() && !result.wrong_plan) {
        result.wrong_plan = About(line, number, "something fits the window but is no match");
      }
    }
    begin = end + 1;
  }
  if (next != found.end() && !result.wrong_answer) {
    result.wrong_answer = About("", 0, "a line that does not exist, or one found twice");
  }
  result.many_misses = misses * 128 > text.size() + 2048;
  return result;
}

}  // namespace trawl::validation
