#include "report.h"

#include <unistd.h>

#include <chrono>
#include <filesystem>
#include <iterator>
#include <string_view>
#include <system_error>

#include "absl/strings/escaping.h"
#include "absl/strings/str_cat.h"
#include "core/planner.h"
#include "reduce.h"

namespace trawl::validation {
namespace {

constexpr const char* kModeNames[] = {"regex", "regex ignoring case", "literal", "literal ignoring case"};
static_assert(std::size(kModeNames) == kModeCount);

// Reducing builds a segment for each try, at some 20 ms apiece.
constexpr int kMaxReductions = 40;
constexpr int kMaxTries = 400;
// Some patterns need a second for one try. Nothing is reported meanwhile.
constexpr std::chrono::seconds kMaxTime{20};

constexpr size_t kLeftOutShown = 20;

std::string Quoted(std::string_view s) {
  constexpr size_t kShown = 300;
  return absl::StrCat("\"", absl::CHexEscape(s.substr(0, kShown)), "\"", s.size() > kShown ? "..." : "");
}

std::string Described(const Query& query) {
  return absl::StrCat(Quoted(query.pattern), query.ignore_case ? " ignoring case" : "",
                      query.literal ? " as a literal" : "");
}

// Where RE2 finds the first match, for a line too long to be shown whole.
std::string Place(const Query& query, std::string_view text) {
  if (text.empty()) return "no text";
  const RE2 re(query.pattern, ReferenceOptions(query));
  absl::string_view match;
  if (!re.ok() || !re.Match(text, 0, text.size(), RE2::UNANCHORED, &match, 1)) return "no match";
  const auto begin = static_cast<size_t>(match.data() - text.data());
  return absl::StrCat("match at ", begin, "-", begin + match.size());
}

// One name per failure being reduced; reductions never overlap, because the
// report's lock is held.
std::string ScratchFile() {
  return (std::filesystem::temp_directory_path() / absl::StrCat("trawl-validate-", ::getpid(), "-reduce.seg")).string();
}

bool Fails(const Query& query, const std::string& text, bool plan_only) {
  const std::string file = ScratchFile();
  const auto corpus = Corpus::Build(file, {{.path = "reduced", .content = text}});
  std::error_code ignored;
  std::filesystem::remove(file, ignored);
  if (!corpus.ok()) return false;
  const Outcome o = Check(*corpus, query, std::chrono::seconds(1));
  return plan_only ? o.wrong_plan.has_value() : o.wrong_answer.has_value();
}

}  // namespace

Query MakeQuery(const std::string& pattern, Mode mode) {
  return {.pattern = pattern,
          .literal = mode == kLiteral || mode == kLiteralIgnoringCase,
          .ignore_case = mode == kRegexIgnoringCase || mode == kLiteralIgnoringCase};
}

void Report::Add(const Query& query, Mode mode, const Outcome& outcome) {
  using enum Outcome::Status;
  const std::lock_guard lock(mu_);
  Counts& c = counts_[mode];
  ++c.total;
  switch (outcome.status) {
    case kRejected:
      ++c.rejected;
      return;
    case kTooLong:
      ++c.too_long;
      break;
    case kTooComplex:
      ++c.too_complex;
      break;
    case kScanTimeout:
      ++c.scan_timeouts;
      std::fprintf(failures_, "Not compared, the plain scan took too long: %s\n", Described(query).c_str());
      return;
    case kEngineTimeout:
      ++c.engine_timeouts;
      std::fprintf(failures_, "Not compared, the engine took too long: %s\n", Described(query).c_str());
      return;
    case kSkippedLines:
      ++c.skipped_lines;
      if (left_out_ != nullptr) std::fprintf(left_out_, "%s\n", Described(query).c_str());
      shortest_left_out_.emplace(query.pattern.size(), Quoted(query.pattern));
      if (shortest_left_out_.size() > kLeftOutShown) shortest_left_out_.erase(std::prev(shortest_left_out_.end()));
      break;
    case kChecked:
      ++c.compared;
      break;
  }
  c.matched += outcome.lines_matched > 0;
  c.narrowed += outcome.narrowed;
  c.with_window += outcome.has_window;
  c.window_is_match += outcome.window_is_match;
  c.many_misses += outcome.many_misses;
  c.lines_matched += outcome.lines_matched;
  c.matches_checked += outcome.matches_checked;
  if (outcome.wrong_answer) {
    ++c.wrong_answers;
    Describe(query, "answer", *outcome.wrong_answer);
  }
  if (outcome.wrong_plan) {
    ++c.wrong_plans;
    Describe(query, "plan", *outcome.wrong_plan);
  }
}

void Report::Describe(const Query& query, const char* kind, const Disagreement& d) {
  std::string out =
      absl::StrCat("WRONG ", kind, ": ", d.what, "\n  pattern ", Described(query), "\n  text    ", Quoted(d.text),
                   "  (file ", d.doc, ", line ", d.line, ", ", d.text.size(), " bytes, ", Place(query, d.text), ")\n");
  const bool plan_only = std::string_view(kind) == "plan";
  if (failures() <= kMaxReductions && Fails(query, d.text, plan_only)) {
    const auto give_up = std::chrono::steady_clock::now() + kMaxTime;
    const auto still_fails = [&](const Query& q, const std::string& t) {
      return std::chrono::steady_clock::now() < give_up && Fails(q, t, plan_only);
    };
    Query small = query;
    std::string text = d.text;
    // Twice, because a shorter pattern often needs less text and vice versa.
    for (int round = 0; round < 2; ++round) {
      text = Reduce(text, [&](const std::string& t) { return still_fails(small, t); }, kMaxTries);
      small.pattern = Reduce(
          small.pattern,
          [&](const std::string& p) {
            Query candidate = small;
            candidate.pattern = p;
            return still_fails(candidate, text);
          },
          kMaxTries);
    }
    absl::StrAppend(
        &out, "  reduced ", Quoted(small.pattern), " on ", Quoted(text), "  plan ",
        Quoted(MakePlan(small.pattern, {.literal = small.literal, .ignore_case = small.ignore_case}).query.ToString()),
        "\n");
  }
  std::fputs(out.c_str(), failures_);
  std::fflush(failures_);
}

uint64_t Report::failures() const {
  uint64_t n = 0;
  for (const Counts& c : counts_) n += c.wrong_answers + c.wrong_plans;
  return n;
}

void Report::Print(std::FILE* out) const {
  const std::lock_guard lock(mu_);
  const auto field = [&](const char* name, uint64_t value) {
    std::fprintf(out, ", \"%s\": %llu", name, static_cast<unsigned long long>(value));
  };
  for (size_t mode = 0; mode < kModeCount; ++mode) {
    const Counts& c = counts_[mode];
    if (c.total == 0) continue;
    std::fprintf(out, "{\"mode\": \"%s\"", kModeNames[mode]);
    field("patterns", c.total);
    field("rejected_by_re2", c.rejected);
    field("over_length_limit", c.too_long);
    field("too_complex", c.too_complex);
    field("scan_timeouts", c.scan_timeouts);
    field("engine_timeouts", c.engine_timeouts);
    field("with_lines_left_out", c.skipped_lines);
    field("compared", c.compared);
    field("with_a_match", c.matched);
    field("narrowed_by_index", c.narrowed);
    field("with_a_window", c.with_window);
    field("window_is_match", c.window_is_match);
    field("many_near_misses", c.many_misses);
    field("lines_matched", c.lines_matched);
    field("matches_checked_against_plan", c.matches_checked);
    field("wrong_answers", c.wrong_answers);
    field("wrong_plans", c.wrong_plans);
    std::fputs("}\n", out);
  }
}

void Report::PrintLeftOut(std::FILE* out) const {
  const std::lock_guard lock(mu_);
  if (shortest_left_out_.empty()) return;
  std::fputs("Lines too long for the pattern were left out for these and longer patterns:\n", out);
  for (const auto& [length, pattern] : shortest_left_out_) std::fprintf(out, "  %s\n", pattern.c_str());
}

}  // namespace trawl::validation
