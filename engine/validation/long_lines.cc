#include "long_lines.h"

#include <algorithm>
#include <functional>
#include <iterator>
#include <random>
#include <string_view>
#include <utility>

#include "absl/strings/str_cat.h"
#include "left_out.h"
#include "re2/re2.h"

namespace trawl::validation {
namespace {

constexpr size_t kShortestLine = 60 << 10;
constexpr size_t kLongestLine = 256 << 10;

// RE2 can need a second for one such line and a complex pattern.
constexpr size_t kLinesAtBorders = 8;
constexpr size_t kLinesAnywhere = 2;

// Around the match. One of several bytes, so that pieces also begin and end
// within a character.
constexpr std::string_view kFillers[] = {" ", "~", "a", "0", "\xE4\xB8\xAD"};

bool Matches(const RE2& re, std::string_view text) {
  return re.Match(text, 0, text.size(), RE2::UNANCHORED, nullptr, 0);
}

std::string FirstMatch(const RE2& re, const std::vector<std::string>& texts) {
  for (const std::string& text : texts) {
    absl::string_view match;
    if (re.Match(text, 0, text.size(), RE2::UNANCHORED, &match, 1) && !match.empty() &&
        match.find('\n') == absl::string_view::npos && match.size() < kShortestLine) {
      return std::string(match);
    }
  }
  return "";
}

std::string Repeated(std::string_view filler, size_t bytes) {
  // What does not fit goes first, so that nothing odd is next to the match.
  std::string out(bytes % filler.size(), '.');
  out.reserve(bytes);
  while (out.size() < bytes) out += filler;
  return out;
}

class Maker {
 public:
  Maker(const Query& query, const RE2& re, std::string match, uint64_t seed)
      : rule_(query, re), match_(std::move(match)), random_(seed), filler_(Filler(re)) {}

  std::vector<Document> Lines() {
    Add("at the start", 0, AnyLength(0));
    const size_t length = AnyLength(0);
    Add("at the end", length - match_.size(), length);
    for (size_t i = 0; i < kLinesAnywhere; ++i) {
      const size_t at = Between(0, kLongestLine - match_.size());
      Add("anywhere", at, AnyLength(at));
    }
    for (size_t i = 0; i < kLinesAtBorders && rule_.piece() < kLongestLine; ++i) {
      const size_t at = AtBorder();
      Add("at a border", at, AnyLength(at));
    }
    return std::move(lines_);
  }

 private:
  size_t Between(size_t low, size_t high) { return std::uniform_int_distribution<size_t>(low, high)(random_); }

  // Long enough for a match at `at`.
  size_t AnyLength(size_t at) { return Between(std::max(kShortestLine, at + match_.size()), kLongestLine); }

  // One that matches nothing by itself, if there is any, so that only the match
  // makes the line match.
  std::string_view Filler(const RE2& re) {
    const size_t first = Between(0, std::size(kFillers) - 1);
    for (size_t i = 0; i < std::size(kFillers); ++i) {
      const std::string_view filler = kFillers[(first + i) % std::size(kFillers)];
      if (!Matches(re, Repeated(filler, 4096))) return filler;
    }
    return kFillers[first];
  }

  // A place where the match ends, lies across or begins at the start or the end
  // of a piece. How far the pieces overlap is up to the engine. This tries what
  // it does now, by the size of the program or by half a piece, and the least
  // that would do. If it changes, these are places like any others.
  size_t AtBorder() {
    const size_t m = match_.size();
    const size_t piece = rule_.piece();
    const size_t overlaps[] = {rule_.program(), piece / 2, m};
    const size_t step = piece - std::min(overlaps[Between(0, std::size(overlaps) - 1)], piece - 1);
    const bool at_end = Between(0, 1) == 1 && piece < kLongestLine - m;
    const size_t first = at_end ? piece : 0;
    const size_t border = first + step * Between(0, (kLongestLine - m - first) / step);
    const size_t before[] = {0, 1, m / 2, m - 1, m, m + 1};  // where the match begins, from the border
    const size_t back = before[Between(0, std::size(before) - 1)];
    const size_t at = border + Between(0, 1) - std::min(border, back);
    return std::min(at, kLongestLine - m);
  }

  // The number keeps the paths apart. In which order files of the same name are
  // returned is not defined.
  void Add(std::string_view what, size_t at, size_t length) {
    lines_.push_back(
        {.path = absl::StrCat(lines_.size(), ": ", what, ", ", at, " of ", length),
         .content = absl::StrCat(Repeated(filler_, at), match_, Repeated(filler_, length - at - match_.size()))});
  }

  const LeftOutRule rule_;
  const std::string match_;
  std::mt19937_64 random_;
  const std::string_view filler_;
  std::vector<Document> lines_;
};

}  // namespace

std::vector<Document> LongLinesFor(const Query& query, const std::vector<std::string>& texts) {
  const RE2 re(query.pattern, ReferenceOptions(query));
  // Read literally, a pattern matches itself and hardly any other text.
  std::string match = re.ok() ? FirstMatch(re, query.literal ? std::vector{query.pattern} : texts) : "";
  if (match.empty()) return {{.path = "no match known", .content = std::string(kShortestLine, 'a')}};
  // Seeded by the pattern, so that a failure can be repeated.
  return Maker(query, re, std::move(match), std::hash<std::string>()(query.pattern)).Lines();
}

}  // namespace trawl::validation
