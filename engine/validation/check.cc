#include "check.h"

#include <algorithm>
#include <limits>
#include <tuple>
#include <utility>
#include <vector>

#include "absl/strings/str_cat.h"
#include "core/trigram_query.h"
#include "limited.h"
#include "made_text.h"
#include "plan_check.h"
#include "re2/re2.h"

namespace trawl::validation {
namespace {

using Clock = std::chrono::steady_clock;

// Per pattern; enough to meet every kind of match a pattern has.
constexpr uint64_t kMaxPlanChecks = 2000;

// How many of the lines that match go into the made text.
constexpr size_t kMaxInserted = 20;

RE2::Options ReferenceOptions(const Query& query) {
  RE2::Options options(RE2::Quiet);
  options.set_case_sensitive(!query.ignore_case);
  options.set_literal(query.literal);
  options.set_never_nl(true);
  return options;
}

// How much of a line the engine reads to find the ranges it returns. In longer
// lines they can therefore be other ones than RE2 finds in the whole line.
constexpr size_t kReadForRanges = 2 * kMaxLineBytes;

// The non-empty matches from left to right, clipped to the first `shown` bytes.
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

// Best first, and in one definite order, so that the same search always shows
// the same files.
std::optional<Disagreement> CheckOrder(const std::vector<FileMatch>& files) {
  for (size_t i = 1; i < files.size(); ++i) {
    const FileMatch& a = files[i - 1];
    const FileMatch& b = files[i];
    if (a.score > b.score || (a.score == b.score && std::tie(a.repo, a.path) <= std::tie(b.repo, b.path))) continue;
    return Disagreement{.what = absl::StrCat(b.path, " belongs before ", a.path), .doc = b.doc, .line = 0, .text = ""};
  }
  return std::nullopt;
}

std::optional<Disagreement> CompareAnswer(const Corpus& corpus, const std::vector<const Line*>& want,
                                          SearchResult result, const RE2& re) {
  if (auto d = CheckOrder(result.files)) return d;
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
                          .doc = file.doc,
                          .line = 0,
                          .text = ""};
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
      if (match.ranges != ExpectedRanges(re, text.substr(0, kReadForRanges), match.text.size()))
        return About(**line, "the wrong ranges");
      ++line;
    }
  }
  return std::nullopt;
}

// For an answer that is incomplete although there was time left. That is right
// only if some line is too long for RE2 to search it for so complex a pattern.
// All other lines still have to be there.
std::optional<Disagreement> CompareWithoutLongLines(const Corpus& corpus, const std::vector<const Line*>& want,
                                                    SearchResult result, const RE2& re) {
  // The engine's own program differs by the few instructions that "(?m)" adds.
  constexpr size_t kMargin = 64;
  const size_t surely_searched = kMaxRegexWork / (static_cast<size_t>(re.ProgramSize()) + kMargin);
  const auto may_be_left_out = [&](const Line& line) { return line.text.size() > surely_searched; };
  if (std::none_of(corpus.lines().begin(), corpus.lines().end(), may_be_left_out)) {
    return Disagreement{.what = "incomplete for no reason"};
  }
  std::sort(result.files.begin(), result.files.end(), [](const auto& a, const auto& b) { return a.doc < b.doc; });
  std::vector<LineKey> got;
  std::vector<const Line*> expected;
  auto w = want.begin();
  const auto expect_lines_before = [&](uint32_t doc) {
    for (; w != want.end() && (*w)->doc < doc; ++w) {
      if (!may_be_left_out(**w)) expected.push_back(*w);
    }
  };
  for (const FileMatch& file : result.files) {
    expect_lines_before(file.doc);
    std::vector<LineKey> listed;
    for (const LineMatch& line : file.lines) listed.emplace_back(file.doc, line.number);
    got.insert(got.end(), listed.begin(), listed.end());
    const bool all_listed = file.lines.size() == file.matching_lines;
    uint64_t least = 0;
    uint64_t most = 0;
    for (; w != want.end() && (*w)->doc == file.doc; ++w) {
      const bool must_be_found = !may_be_left_out(**w);
      least += must_be_found;
      ++most;
      // Large responses leave out lines. Then only the number tells.
      if ((must_be_found && all_listed) || std::binary_search(listed.begin(), listed.end(), KeyOf(**w))) {
        expected.push_back(*w);
      }
    }
    if (file.matching_lines < least || file.matching_lines > most) {
      return Disagreement{.what = absl::StrCat("counted ", file.matching_lines, " lines, not ", least, " to ", most),
                          .doc = file.doc};
    }
  }
  expect_lines_before(std::numeric_limits<uint32_t>::max());
  return CompareLines(expected, got, corpus);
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

Outcome Check(const Corpus& corpus, const Query& query, std::chrono::milliseconds budget) {
  using enum Outcome::Status;
  Outcome outcome;
  const auto stop_with = [&](Outcome::Status status) {
    outcome.status = status;
    return outcome;
  };
  SearchOptions options;
  options.pattern = query.pattern;
  options.literal = query.literal;
  options.ignore_case = query.ignore_case;
  options.max_files = options.max_lines_per_file = std::numeric_limits<uint32_t>::max();
  // What is over the engine's limits it has to refuse, not to search for.
  const auto expect_refusal = [&](Outcome::Status status) {
    if (!absl::IsInvalidArgument(Search(corpus.segment(), options).status())) {
      outcome.wrong_answer = Disagreement{.what = "a pattern over the limits is not refused"};
    }
    return stop_with(status);
  };
  if (query.pattern.empty() || query.pattern.size() > kMaxPatternBytes) return expect_refusal(kTooLong);
  const RE2 re(query.pattern, ReferenceOptions(query));
  if (!re.ok()) return stop_with(kRejected);
  if (static_cast<size_t>(re.ProgramSize()) > kMaxProgramSize) return expect_refusal(kTooComplex);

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
  outcome.has_window = !plan.window.window.empty();
  outcome.window_is_match = outcome.has_window && plan.window.is_match;
  CheckPlan(plan, want, re, &outcome);

  const auto deadline = Clock::now() + 2 * budget;
  options.stop_at = deadline;
  auto result = Search(corpus.segment(), options);
  if (!result.ok()) {
    outcome.wrong_answer = Disagreement{.what = absl::StrCat("the engine fails: ", result.status().ToString())};
    return outcome;
  }
  if (result->incomplete) {
    if (Clock::now() >= deadline) return stop_with(kEngineTimeout);
    outcome.wrong_answer = CompareWithoutLongLines(corpus, want, *std::move(result), re);
    return stop_with(kSkippedLines);
  }
  outcome.wrong_answer = CompareLimited(corpus.segment(), options, *result);
  if (outcome.wrong_answer) return outcome;
  outcome.wrong_answer = CompareAnswer(corpus, want, *std::move(result), re);
  if (outcome.wrong_answer) return outcome;

  std::vector<std::string_view> matching;
  for (const Line* line : want) {
    if (matching.size() == kMaxInserted) break;
    matching.push_back(line->text);
  }
  MadeTextResult made = CheckOnMadeText(plan, options, re, matching);
  outcome.wrong_answer = std::move(made.wrong_answer);
  if (!outcome.wrong_plan) outcome.wrong_plan = std::move(made.wrong_plan);
  outcome.many_misses = made.many_misses;
  return outcome;
}

}  // namespace trawl::validation
