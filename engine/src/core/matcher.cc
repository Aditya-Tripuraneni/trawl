#include "core/matcher.h"

#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"

namespace trawl {

absl::StatusOr<std::unique_ptr<LineMatcher>> LineMatcher::Create(const SearchOptions& options) {
  if (options.pattern.empty()) return absl::InvalidArgumentError("the pattern is empty");
  if (options.pattern.size() > kMaxPatternBytes) {
    return absl::InvalidArgumentError(absl::StrCat("the pattern is over ", kMaxPatternBytes, " bytes"));
  }
  RE2::Options re2_options(RE2::Quiet);
  re2_options.set_case_sensitive(!options.ignore_case);
  re2_options.set_literal(options.literal);
  re2_options.set_never_nl(true);
  re2_options.set_never_capture(true);
  re2_options.set_max_mem(int64_t{64} << 20);
  auto regex = std::make_unique<RE2>(options.pattern, re2_options);
  if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));

  Plan plan = MakePlan(options.pattern, {.literal = options.literal, .ignore_case = options.ignore_case});
  if (!options.literal && !plan.line_by_line) {
    // Makes "^" and "$" match at every line when many are searched at once.
    // The pattern was checked on its own first, so that a stray ")" cannot
    // pair up with anything added here.
    regex = std::make_unique<RE2>(absl::StrCat("(?m)", options.pattern), re2_options);
    if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));
  }
  return std::unique_ptr<LineMatcher>(new LineMatcher(std::move(plan), std::move(regex)));
}

LineMatcher::LineMatcher(Plan plan, std::unique_ptr<RE2> regex) : plan_(std::move(plan)), regex_(std::move(regex)) {
  const RequiredLiterals& literals = plan_.literals;
  if (literals.is_whole) {
    one_literal_.emplace(literals.any_of[0], literals.ignore_case);
    strategy_ = Strategy::kLiteral;
  } else if (literals.any_of.size() == 1 && literals.ShortestLength() >= 2) {
    // A single character is on so many lines that starting RE2 for each takes
    // longer than running it over everything.
    one_literal_.emplace(literals.any_of[0], literals.ignore_case);
    strategy_ = Strategy::kLiteralFirst;
  } else if (literals.ShortestLength() >= MultiLiteralFinder::kMinLength) {
    many_literals_.emplace(literals.any_of, literals.ignore_case);
    strategy_ = Strategy::kLiteralFirst;
  } else {
    strategy_ = plan_.line_by_line ? Strategy::kLineByLine : Strategy::kWholeText;
  }
}

LineMatcher::Strategy LineMatcher::StrategyFor(bool exotic) const {
  // The literal finders fold only ASCII letters, which is not enough here.
  if (exotic && plan_.folds_case) return plan_.line_by_line ? Strategy::kLineByLine : Strategy::kWholeText;
  return strategy_;
}

size_t LineMatcher::FindCandidate(Strategy strategy, std::string_view text, size_t from) const {
  switch (strategy) {
    case Strategy::kLiteral:
      return FindWholeLiteral(text, from);
    case Strategy::kLiteralFirst:
      return one_literal_ ? one_literal_->Find(text, from) : many_literals_->Find(text, from);
    case Strategy::kWholeText: {
      absl::string_view match;
      if (!regex_->Match(text, from, text.size(), RE2::UNANCHORED, &match, 1)) return npos;
      return static_cast<size_t>(match.data() - text.data());
    }
    case Strategy::kLineByLine:
      return from;
  }
  return npos;
}

size_t LineMatcher::FindWholeLiteral(std::string_view text, size_t from) const {
  size_t at = one_literal_->Find(text, from);
  while (at != npos && !EdgesHold(text, at, at + one_literal_->size())) at = one_literal_->Find(text, at + 1);
  return at;
}

bool LineMatcher::EdgesHold(std::string_view text, size_t begin, size_t end) const {
  const auto holds = [](Edge edge, bool at_text_edge, char outside, char inside) {
    switch (edge) {
      case Edge::kNone:
        return true;
      case Edge::kLineEdge:
        return at_text_edge || outside == '\n';
      case Edge::kWordBoundary:
        return IsWordByte(inside) != (!at_text_edge && IsWordByte(outside));
    }
    return false;
  };
  const bool at_start = begin == 0;
  const bool at_end = end == text.size();
  return holds(plan_.literals.before, at_start, at_start ? '\0' : text[begin - 1], text[begin]) &&
         holds(plan_.literals.after, at_end, at_end ? '\0' : text[end], text[end - 1]);
}

bool LineMatcher::Matches(std::string_view line) const {
  // Asking only whether there is a match spares RE2 finding out where.
  return regex_->Match(line, 0, line.size(), RE2::UNANCHORED, nullptr, 0);
}

std::optional<ByteRange> LineMatcher::FindInLine(std::string_view line, size_t from) const {
  if (strategy_ == Strategy::kLiteral && !plan_.folds_case) {
    const size_t at = FindWholeLiteral(line, from);
    if (at == npos) return std::nullopt;
    return ByteRange{static_cast<uint32_t>(at), static_cast<uint32_t>(at + one_literal_->size())};
  }
  absl::string_view match;
  if (from > line.size() || !regex_->Match(line, from, line.size(), RE2::UNANCHORED, &match, 1)) return std::nullopt;
  const auto begin = static_cast<uint32_t>(match.data() - line.data());
  return ByteRange{begin, begin + static_cast<uint32_t>(match.size())};
}

}  // namespace trawl
