#include "core/matcher.h"

#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"

namespace trawl {

std::string_view WithoutFinalNewline(std::string_view content) {
  if (content.ends_with('\n')) content.remove_suffix(1);
  return content;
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
  re2_options.set_never_capture(true);
  re2_options.set_max_mem(int64_t{64} << 20);
  auto regex = std::make_unique<RE2>(options.pattern, re2_options);
  if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));

  Plan plan = MakePlan(options.pattern, {.literal = options.literal, .ignore_case = options.ignore_case});
  if (!options.literal && !plan.line_by_line) {
    // Makes "^" and "$" match at every line when a whole file is searched at
    // once. The pattern was checked on its own first, so that a stray ")"
    // cannot pair up with anything added here.
    regex = std::make_unique<RE2>(absl::StrCat("(?m)", options.pattern), re2_options);
    if (!regex->ok()) return absl::InvalidArgumentError(absl::StrCat("bad pattern: ", regex->error()));
  }
  return std::unique_ptr<LineMatcher>(new LineMatcher(std::move(plan), std::move(regex)));
}

LineMatcher::LineMatcher(Plan plan, std::unique_ptr<RE2> regex) : plan_(std::move(plan)), regex_(std::move(regex)) {
  const RequiredLiteral& literal = plan_.literal;
  if (!literal.empty()) finder_.emplace(literal.text, literal.ignore_case);
  if (literal.is_whole && !literal.empty()) {
    strategy_ = Strategy::kLiteral;
  } else if (finder_) {
    strategy_ = Strategy::kLiteralThenRegex;
  } else if (plan_.line_by_line) {
    strategy_ = Strategy::kLineByLine;
  } else {
    strategy_ = Strategy::kWholeFile;
  }
}

std::optional<ByteRange> LineMatcher::FindInLine(std::string_view line, size_t from) const {
  absl::string_view match;
  if (from > line.size() || !regex_->Match(line, from, line.size(), RE2::UNANCHORED, &match, 1)) return std::nullopt;
  const auto begin = static_cast<uint32_t>(match.data() - line.data());
  return ByteRange{begin, begin + static_cast<uint32_t>(match.size())};
}

}  // namespace trawl
