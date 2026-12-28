#include "left_out.h"

#include <algorithm>

#include "core/searcher.h"

namespace trawl::validation {
namespace {

// Mostly the engine lets "^" and "$" match at newlines, which makes the program
// larger, sometimes by much: without that, a fixed string after "^" is no part
// of it. This takes the larger one, and so never expects too much.
size_t ProgramSize(const Query& query, const RE2& re) {
  const int multiline = query.literal ? 0 : RE2("(?m)" + query.pattern, re.options()).ProgramSize();
  return static_cast<size_t>(std::max({1, re.ProgramSize(), multiline}));
}

bool IsDigit(char c) { return c >= '0' && c <= '9'; }

// The end of the class that begins at `at`, for a pattern that RE2 accepts.
size_t EndOfClass(std::string_view pattern, size_t at) {
  ++at;
  if (at < pattern.size() && pattern[at] == '^') ++at;
  // A "]" right at the beginning is an ordinary character.
  for (bool first = true; at < pattern.size() && (first || pattern[at] != ']'); first = false) {
    const std::string_view rest = pattern.substr(at);
    const size_t name_end = rest.starts_with("[:") ? rest.find(":]", 2) : std::string_view::npos;
    at += name_end != std::string_view::npos ? name_end + 2 : rest.starts_with('\\') ? 2 : 1;
  }
  return at + 1;
}

// Whether `rest` begins with "{n,}". RE2 takes "{02,}" for ordinary text.
bool StartsWithOpenRange(std::string_view rest) {
  size_t at = 1;
  while (at < rest.size() && IsDigit(rest[at])) ++at;
  return at > 1 && (at == 2 || rest[1] != '0') && rest.substr(at).starts_with(",}");
}

}  // namespace

bool RepeatsWithoutLimit(std::string_view pattern) {
  for (size_t at = 0; at < pattern.size();) {
    const std::string_view rest = pattern.substr(at);
    if (rest.starts_with("\\Q")) {
      const size_t end = rest.find("\\E", 2);
      if (end == std::string_view::npos) return false;
      at += end + 2;
    } else if (rest.front() == '\\') {
      at += 2;
    } else if (rest.front() == '[') {
      at = EndOfClass(pattern, at);
    } else if (rest.front() == '*' || rest.front() == '+' || (rest.front() == '{' && StartsWithOpenRange(rest))) {
      return true;
    } else {
      ++at;
    }
  }
  return false;
}

LeftOutRule::LeftOutRule(const Query& query, const RE2& re)
    : re_(re),
      program_(ProgramSize(query, re)),
      piece_(kMaxRegexWork / program_),
      all_matches_fit_((query.literal || !RepeatsWithoutLimit(query.pattern)) && program_ <= piece_ / 2) {}

bool LeftOutRule::MayLeaveOut(std::string_view line) const {
  return line.size() > piece_ && !all_matches_fit_ && !HasShortMatch(line);
}

// Every match of up to half a piece lies within one of these stretches. The rest
// of the line is there for "^", "$" and "\b" to look at.
bool LeftOutRule::HasShortMatch(std::string_view line) const {
  const size_t half = piece_ / 2;
  for (size_t begin = 0; begin < line.size(); begin += half) {
    const size_t end = std::min(begin + 2 * half, line.size());
    absl::string_view match;
    if (re_.Match(line, begin, end, RE2::UNANCHORED, &match, 1) && match.size() <= half) return true;
  }
  return false;
}

}  // namespace trawl::validation
