#include "check.h"

#include <algorithm>
#include <limits>
#include <tuple>
#include <utility>
#include <vector>

#include "absl/strings/ascii.h"
#include "absl/strings/match.h"
#include "absl/strings/str_cat.h"
#include "core/trigram_query.h"
#include "re2/re2.h"

namespace trawl::validation {
namespace {

using Clock = std::chrono::steady_clock;

// Per pattern; enough to meet every kind of match a pattern has.
constexpr uint64_t kMaxPlanChecks = 2000;

RE2::Options ReferenceOptions(const Query& query) {
  RE2::Options options(RE2::Quiet);
  options.set_case_sensitive(!query.ignore_case);
  options.set_literal(query.literal);
  options.set_never_nl(true);
  // RE2 rejects patterns that need more than this, so it has to be the
  // engine's limit for both to accept the same ones.
  options.set_max_mem(int64_t{64} << 20);
  return options;
}

// What the engine promises for LineMatch::ranges: the non-empty matches from
// left to right, clipped to the part of the line it returns.
std::vector<ByteRange> ExpectedRanges(const RE2& re, std::string_view line, size_t shown) {
  std::vector<ByteRange> out;
  for (size_t from = 0; from <= line.size() && out.size() < kMaxRangesPerLine;) {
    absl::string_view match;
    if (!re.Match(line, from, line.size(), RE2::UNANCHORED, &match, 1)) break;
    const auto begin = static_cast<size_t>(match.data() - line.data());
    const size_t end = begin + match.size();
    if (begin >= shown) break;
    if (!match.empty()) out.push_back({static_cast<uint32_t>(begin), static_cast<uint32_t>(std::min(end, shown))});
    from = match.empty() ? end + 1 : end;
  }
  return out;
}

std::vector<uint32_t> TrigramsOf(std::string_view text) {
  const std::string lower = absl::AsciiStrToLower(text);
  const auto byte = [&](size_t i) { return uint32_t{static_cast<unsigned char>(lower[i])}; };
  std::vector<uint32_t> out;
  for (size_t i = 0; i + 2 < lower.size(); ++i) out.push_back(byte(i) << 16 | byte(i + 1) << 8 | byte(i + 2));
  std::sort(out.begin(), out.end());
  return out;
}

bool Satisfies(const TrigramQuery& query, const std::vector<uint32_t>& trigrams) {
  const auto has = [&](uint32_t t) { return std::binary_search(trigrams.begin(), trigrams.end(), t); };
  const auto holds = [&](const TrigramQuery& sub) { return Satisfies(sub, trigrams); };
  switch (query.op) {
    case TrigramQuery::Op::kAll:
      return true;
    case TrigramQuery::Op::kNone:
      return false;
    case TrigramQuery::Op::kAnd:
      return std::all_of(query.trigrams.begin(), query.trigrams.end(), has) &&
             std::all_of(query.subs.begin(), query.subs.end(), holds);
    case TrigramQuery::Op::kOr:
      return std::any_of(query.trigrams.begin(), query.trigrams.end(), has) ||
             std::any_of(query.subs.begin(), query.subs.end(), holds);
  }
  return false;
}

// Files with these characters are always candidates when ignoring case.
bool HoldsExoticLetter(std::string_view text) {
  return absl::StrContains(text, "\u212A") || absl::StrContains(text, "\u017F");
}

using LineKey = std::pair<uint32_t, uint32_t>;  // file, line number
LineKey KeyOf(const Line& line) { return {line.doc, line.number}; }

Disagreement About(const Line& line, std::string what) {
  return {.what = std::move(what), .doc = line.doc, .line = line.number, .text = std::string(line.text)};
}

std::optional<Disagreement> CompareLines(const std::vector<const Line*>& want, const std::vector<LineKey>& got,
                                         const Corpus& corpus) {
  auto w = want.begin();
  auto g = got.begin();
  while (w != want.end() || g != got.end()) {
    if (w != want.end() && (g == got.end() || KeyOf(**w) < *g)) return About(**w, "a matching line is missing");
    if (w == want.end() || *g < KeyOf(**w)) {
      const auto line = std::lower_bound(corpus.lines().begin(), corpus.lines().end(), *g,
                                         [](const Line& l, const LineKey& key) { return KeyOf(l) < key; });
      if (line == corpus.lines().end() || KeyOf(*line) != *g) {
        return Disagreement{.what = "a line that does not exist", .doc = g->first, .line = g->second, .text = ""};
      }
      return About(*line, "a line that does not match");
    }
    ++w;
    ++g;
  }
  return std::nullopt;
}

std::optional<Disagreement> CompareAnswer(const Corpus& corpus, const std::vector<const Line*>& want,
                                          SearchResult result, const RE2& re) {
  std::sort(result.files.begin(), result.files.end(), [](const auto& a, const auto& b) { return a.doc < b.doc; });
  if (result.lines_matched != want.size() && !want.empty() && result.lines_matched == 0) {
    return About(*want[0], "a matching line is missing");
  }

  // Lines are left out of the response once it is large. Counts still have to
  // be right; only where all lines are present can they be compared one by one.
  size_t rendered = 0;
  std::vector<LineKey> got;
  std::vector<const Line*> comparable;
  auto w = want.begin();
  for (const FileMatch& file : result.files) {
    for (; w != want.end() && (*w)->doc < file.doc; ++w) return About(**w, "a matching line is missing");
    const auto first = w;
    while (w != want.end() && (*w)->doc == file.doc) ++w;
    for (const LineMatch& line : file.lines) rendered += line.text.size() + 8 * line.ranges.size() + 64;
    if (file.lines.size() == file.matching_lines) {
      comparable.insert(comparable.end(), first, w);
      for (const LineMatch& line : file.lines) got.emplace_back(file.doc, line.number);
    } else if (file.matching_lines != static_cast<uint64_t>(w - first)) {
      return Disagreement{.what = absl::StrCat("counted ", file.matching_lines, " lines, not ", w - first),
                          .doc = file.doc, .line = 0, .text = ""};
    }
  }
  if (w != want.end()) return About(**w, "a matching line is missing");
  if (auto d = CompareLines(comparable, got, corpus)) return d;
  if (result.lines_matched != want.size() || result.files_matched != result.files.size()) {
    return Disagreement{.what = absl::StrCat("the totals say ", result.lines_matched, " lines, not ", want.size())};
  }
  if (got.size() != want.size() && rendered < kMaxRenderedBytes / 2) {
    return Disagreement{.what = "lines were left out of a small response"};
  }

  auto line = comparable.begin();
  for (const FileMatch& file : result.files) {
    if (file.lines.size() != file.matching_lines) continue;
    for (const LineMatch& match : file.lines) {
      const std::string_view text = (*line)->text;
      if (!text.starts_with(match.text) || match.truncated != (match.text.size() < text.size())) {
        return About(**line, "the wrong text for a line");
      }
      if (match.ranges != ExpectedRanges(re, text, match.text.size())) return About(**line, "the wrong ranges");
      ++line;
    }
  }
  return std::nullopt;
}

void CheckPlan(const Plan& plan, const std::vector<const Line*>& matching, const RE2& re, Outcome* outcome) {
  for (const Line* line : matching) {
    for (const ByteRange& r : ExpectedRanges(re, line->text, line->text.size())) {
      if (++outcome->matches_checked > kMaxPlanChecks) return;
      const std::string_view match = line->text.substr(r.begin, r.end - r.begin);
      if (PlanAdmits(plan, match)) continue;
      outcome->wrong_plan = About(*line, absl::StrCat("the plan rules out the match at ", r.begin, "-", r.end));
      return;
    }
  }
}

}  // namespace

bool PlanAdmits(const Plan& plan, std::string_view text) {
  if (plan.folds_case && HoldsExoticLetter(text)) return true;
  if (!Satisfies(plan.query, TrigramsOf(text))) return false;
  const RequiredLiterals& literals = plan.literals;
  if (literals.empty()) return true;
  return std::any_of(literals.any_of.begin(), literals.any_of.end(), [&](const std::string& s) {
    return literals.ignore_case ? absl::StrContains(absl::AsciiStrToLower(text), absl::AsciiStrToLower(s))
                                : absl::StrContains(text, s);
  });
}

Outcome Check(const Corpus& corpus, const Query& query, std::chrono::milliseconds budget) {
  using enum Outcome::Status;
  Outcome outcome;
  const auto stop_with = [&](Outcome::Status status) {
    outcome.status = status;
    return outcome;
  };
  if (query.pattern.empty() || query.pattern.size() > kMaxPatternBytes) return stop_with(kTooLong);
  const RE2 re(query.pattern, ReferenceOptions(query));
  if (!re.ok()) return stop_with(kRejected);

  const auto scan_deadline = Clock::now() + budget;
  std::vector<const Line*> want;
  for (size_t i = 0; i < corpus.lines().size(); ++i) {
    if (i % 64 == 0 && Clock::now() >= scan_deadline) return stop_with(kScanTimeout);
    const Line& line = corpus.lines()[i];
    if (re.Match(line.text, 0, line.text.size(), RE2::UNANCHORED, nullptr, 0)) want.push_back(&line);
  }
  outcome.lines_matched = want.size();

  const Plan plan = MakePlan(query.pattern, {.literal = query.literal, .ignore_case = query.ignore_case});
  outcome.narrowed = !Evaluate(plan.query, corpus.segment()).all;
  CheckPlan(plan, want, re, &outcome);

  SearchOptions options;
  options.pattern = query.pattern;
  options.literal = query.literal;
  options.ignore_case = query.ignore_case;
  options.max_files = options.max_lines_per_file = std::numeric_limits<uint32_t>::max();
  options.stop_at = Clock::now() + 2 * budget;
  auto result = Search(corpus.segment(), options);
  if (!result.ok()) {
    outcome.wrong_answer = Disagreement{.what = absl::StrCat("the engine fails: ", result.status().ToString())};
    return outcome;
  }
  if (result->incomplete) return stop_with(kEngineTimeout);
  outcome.wrong_answer = CompareAnswer(corpus, want, *std::move(result), re);
  return outcome;
}

}  // namespace trawl::validation
