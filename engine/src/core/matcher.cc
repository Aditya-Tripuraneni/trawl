#include "core/matcher.h"

#include <algorithm>
#include <cmath>
#include <limits>
#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"
#include "core/simd.h"

namespace trawl {
namespace {

// Rough costs, in nanoseconds, from engine/bench/search_bench.cc. First those
// of going through a byte of text.
constexpr double kLiteralNs = 0.05;
constexpr double kManyLiteralsNs = 0.1;
constexpr double kWindowNs = 0.25;
// Then those of each place found: running RE2 on its line, or just going on
// with the next line.
constexpr double kConfirmNs = 150;
constexpr double kNextLineNs = 10;

// An estimate of how many bytes in source code start one of the literals.
double Frequency(const RequiredLiterals& literals) {
  double sum = 0;
  for (const std::string& s : literals.any_of) {
    double f = 1;
    for (const char c : s) {
      ByteSet set = ByteSet::Of(static_cast<unsigned char>(c));
      if (literals.ignore_case) set.FoldCase();
      f *= set.Frequency();
    }
    sum += f;
  }
  return sum;
}

}  // namespace

Strategy ChooseStrategy(const Plan& plan, bool simd) {
  const RequiredLiterals& literals = plan.literals;
  if (literals.is_whole) return Strategy::kLiteral;
  // Any finder beats RE2 on its own, even one that stops at most lines: RE2 has
  // to stop at every match too. If it stops at many lines for nothing, then
  // ForEachLine() gives it up.
  Strategy best = plan.line_by_line ? Strategy::kLineByLine : Strategy::kWholeText;
  double lowest = std::numeric_limits<double>::infinity();
  const auto consider = [&](Strategy strategy, double cost) {
    if (cost >= lowest) return;
    lowest = cost;
    best = strategy;
  };
  if (literals.any_of.size() == 1) {
    consider(Strategy::kLiteralFirst, kLiteralNs + Frequency(literals) * kConfirmNs);
  } else if (simd && literals.ShortestLength() >= MultiLiteralFinder::kMinLength) {
    // Without SIMD, looking for several strings is slower than RE2.
    consider(Strategy::kLiteralFirst, kManyLiteralsNs + Frequency(literals) * kConfirmNs);
  }
  if (!plan.window.window.empty()) {
    const double frequency = std::exp2(-plan.window.rarity / 16.0);
    if (plan.window.is_match) {
      consider(Strategy::kWindow, kWindowNs + frequency * kNextLineNs);
    } else {
      consider(Strategy::kWindowFirst, kWindowNs + frequency * kConfirmNs);
    }
  }
  return best;
}

absl::StatusOr<std::unique_ptr<LineMatcher>> LineMatcher::Create(const SearchOptions& options) {
  if (options.pattern.empty()) return absl::InvalidArgumentError("the pattern is empty");
  if (options.pattern.size() > kMaxPatternBytes) {
    return absl::InvalidArgumentError(absl::StrCat("the pattern is over ", kMaxPatternBytes, " bytes"));
  }
  RE2::Options re2_options(RE2::Quiet);
  re2_options.set_case_sensitive(!options.ignore_case);
  re2_options.set_literal(options.literal);
  re2_options.set_never_nl(true);
  auto regex = std::make_unique<RE2>(options.pattern, re2_options);
  if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));
  if (static_cast<size_t>(regex->ProgramSize()) > kMaxProgramSize) {
    return absl::InvalidArgumentError("the pattern is too complex");
  }

  Plan plan = MakePlan(options.pattern, {.literal = options.literal, .ignore_case = options.ignore_case});
  if (!options.literal && !plan.line_by_line) {
    // Makes "^" and "$" match at every line when many are searched at once.
    // The pattern was checked on its own first, so that a stray ")" cannot
    // pair up with anything added here.
    regex.reset();  // the two need not take up memory at the same time
    regex = std::make_unique<RE2>(absl::StrCat("(?m)", options.pattern), re2_options);
    if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));
  }
  return std::unique_ptr<LineMatcher>(new LineMatcher(std::make_shared<const Plan>(std::move(plan)), std::move(regex)));
}

std::unique_ptr<LineMatcher> LineMatcher::Clone() const {
  // Compiled once already, so it cannot fail now.
  auto regex = std::make_unique<RE2>(regex_->pattern(), regex_->options());
  return std::unique_ptr<LineMatcher>(new LineMatcher(plan_, std::move(regex)));
}

LineMatcher::LineMatcher(std::shared_ptr<const Plan> plan, std::unique_ptr<RE2> regex)
    : plan_(std::move(plan)),
      regex_(std::move(regex)),
      strategy_(ChooseStrategy(*plan_, HasSimd())) {
  const auto program_size = static_cast<size_t>(std::max(1, regex_->ProgramSize()));
  max_regex_bytes_ = kMaxRegexWork / program_size;
  // If nothing repeats without limit, no match is longer than the program: each
  // byte takes RE2 through an instruction, and never through the same one again.
  const size_t half = max_regex_bytes_ / 2;
  pieces_tell_all_ = !plan_->unbounded && program_size <= half;
  // Only a fixed string after "\A" is left out of the program. What matches then
  // begins with the line, and its first piece has room for both: one half for the
  // program, and one for the string. That is no longer than the pattern, and
  // half * half >= program_size * half, which is about kMaxRegexWork / 2.
  static_assert(kMaxPatternBytes * kMaxPatternBytes < kMaxRegexWork / 4);
  // With more overlap than half, RE2 would read most of the line several times.
  overlap_ = pieces_tell_all_ ? program_size : half;

  const RequiredLiterals& literals = plan_->literals;
  if (strategy_ == Strategy::kWindow || strategy_ == Strategy::kWindowFirst) {
    window_.emplace(plan_->window.window);
  } else if (strategy_ == Strategy::kLiteral || strategy_ == Strategy::kLiteralFirst) {
    if (literals.any_of.size() == 1) {
      one_literal_.emplace(literals.any_of[0], literals.ignore_case);
    } else {
      many_literals_.emplace(literals.any_of, literals.ignore_case);
    }
  }
}

bool LineMatcher::NeedsConfirming(Strategy strategy) {
  return strategy == Strategy::kLiteralFirst || strategy == Strategy::kWindowFirst || strategy == Strategy::kLineByLine;
}

Strategy LineMatcher::StrategyFor(std::string_view text, bool exotic) const {
  // The finders fold only ASCII letters, which is not enough here.
  const bool regex_only = strategy_ == Strategy::kWholeText || (exotic && plan_->folds_case);
  return regex_only ? RegexOnly(text) : strategy_;
}

size_t LineMatcher::FindCandidate(Strategy strategy, std::string_view text, size_t from, MatchWork& work) const {
  switch (strategy) {
    case Strategy::kLiteral:
      return FindWholeLiteral(text, from);
    case Strategy::kLiteralFirst:
      return one_literal_ ? one_literal_->Find(text, from) : many_literals_->Find(text, from);
    case Strategy::kWindow:
    case Strategy::kWindowFirst:
      return window_->Find(text, from);
    case Strategy::kWholeText: {
      absl::string_view match;
      const bool found = regex_->Match(text, from, text.size(), RE2::UNANCHORED, &match, 1);
      ++work.regex_calls;
      work.regex_bytes +=
          static_cast<size_t>((found ? match.data() + match.size() : text.data() + text.size()) - text.data()) - from;
      return found ? static_cast<size_t>(match.data() - text.data()) : npos;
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
  return holds(plan_->literals.before, at_start, at_start ? '\0' : text[begin - 1], text[begin]) &&
         holds(plan_->literals.after, at_end, at_end ? '\0' : text[end], text[end - 1]);
}

std::optional<bool> LineMatcher::Matches(std::string_view line, absl::FunctionRef<bool()> stop, MatchWork& work) const {
  for (size_t begin = 0;; begin += max_regex_bytes_ - overlap_) {
    const size_t end = std::min(begin + max_regex_bytes_, line.size());
    ++work.regex_calls;
    work.regex_bytes += end - begin;
    // Asking only whether there is a match spares RE2 finding out where.
    if (regex_->Match(line, begin, end, RE2::UNANCHORED, nullptr, 0)) return true;
    if (end == line.size()) break;
    if (stop()) return std::nullopt;
  }
  if (line.size() > max_regex_bytes_ && !pieces_tell_all_) work.skipped_lines = true;
  return false;
}

std::optional<ByteRange> LineMatcher::FindInLine(std::string_view line, size_t from) const {
  if (strategy_ == Strategy::kLiteral && !plan_->folds_case) {
    const size_t at = FindWholeLiteral(line, from);
    if (at == npos) return std::nullopt;
    return ByteRange{static_cast<uint32_t>(at), static_cast<uint32_t>(at + one_literal_->size())};
  }
  absl::string_view match;
  if (from > line.size() || line.size() > max_regex_bytes_) return std::nullopt;
  if (!regex_->Match(line, from, line.size(), RE2::UNANCHORED, &match, 1)) return std::nullopt;
  const auto begin = static_cast<uint32_t>(match.data() - line.data());
  return ByteRange{begin, begin + static_cast<uint32_t>(match.size())};
}

}  // namespace trawl
