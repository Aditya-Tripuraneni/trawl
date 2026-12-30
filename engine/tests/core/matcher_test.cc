#include "core/matcher.h"

#include <pthread.h>

#include <algorithm>
#include <cstdint>
#include <memory>
#include <random>
#include <string>
#include <string_view>
#include <vector>

#include "core/planner.h"
#include "gtest/gtest.h"
#include "re2/re2.h"

namespace trawl {
namespace {

// Runs on a thread with as little stack as a std::thread has on macOS. On Linux
// it is usually 8 MiB, and so is that of the main thread, which would hide the
// problem.
void RunOnSmallStack(void (*run)()) {
  constexpr size_t kStackBytes = 512 << 10;
  pthread_attr_t attributes;
  ASSERT_EQ(pthread_attr_init(&attributes), 0);
  ASSERT_EQ(pthread_attr_setstacksize(&attributes, kStackBytes), 0);
  pthread_t thread;
  const auto body = [](void* argument) -> void* {
    reinterpret_cast<void (*)()>(argument)();
    return nullptr;
  };
  ASSERT_EQ(pthread_create(&thread, &attributes, body, reinterpret_cast<void*>(run)), 0);
  ASSERT_EQ(pthread_join(thread, nullptr), 0);
  ASSERT_EQ(pthread_attr_destroy(&attributes), 0);
}

// The planner is recursive. A pattern that used up the stack would end the
// shard, and then the other replicas that the search is sent to.
TEST(LineMatcher, SurvivesDeeplyNestedPatterns) {
  RunOnSmallStack([] {
    for (const std::string open : {"(", "(?i:", "(?:a|", "(a|b"}) {
      for (size_t depth = 1; depth <= 1000; depth += depth < 100 ? 1 : 50) {
        SearchOptions options;
        for (size_t i = 0; i < depth; ++i) options.pattern += open;
        options.pattern += "needle" + std::string(depth, ')');
        if (options.pattern.size() > kMaxPatternBytes) break;
        const auto matcher = LineMatcher::Create(options);
        ASSERT_TRUE(matcher.ok()) << matcher.status();
        EXPECT_TRUE((*matcher)->FindInLine("a needle").has_value()) << options.pattern;
      }
    }
  });
}

// Planning can take far longer than compiling the pattern.
TEST(LineMatcher, ClonesShareThePlan) {
  for (const char* pattern : {"needle", "foo|needle", "[a-z]{4}le", "n.*le", "[0-9]"}) {
    SearchOptions options;
    options.pattern = pattern;
    options.ignore_case = true;
    const auto matcher = LineMatcher::Create(options);
    ASSERT_TRUE(matcher.ok()) << matcher.status();
    const auto clone = (*matcher)->Clone();
    EXPECT_EQ(&clone->plan(), &(*matcher)->plan()) << pattern;
    for (const char* line : {"a needle", "A NEEDLE", "nothing", "7"}) {
      EXPECT_EQ(clone->FindInLine(line), (*matcher)->FindInLine(line)) << pattern << " in " << line;
    }
  }
}

Strategy Choose(const char* pattern, bool simd = true) { return ChooseStrategy(MakePlan(pattern, {}), simd); }

TEST(ChooseStrategy, RunsRe2AloneOnlyIfNothingElseWorks) {
  EXPECT_EQ(Choose("kfree"), Strategy::kLiteral);
  EXPECT_EQ(Choose("kfree\\(\\w+\\)"), Strategy::kLiteralFirst);
  EXPECT_EQ(Choose("[a-z0-9._/-]+"), Strategy::kWindow);
  // Most lines have this window, and still it is no worse than RE2 by itself,
  // which has to stop at the same lines.
  EXPECT_EQ(Choose("[:*]([^:?/]+)"), Strategy::kWindowFirst);
  EXPECT_EQ(Choose("x*"), Strategy::kWholeText);
  EXPECT_EQ(Choose("\\Ax*"), Strategy::kLineByLine);
  EXPECT_EQ(Choose("\\A.*kfree"), Strategy::kLiteralFirst);
}

TEST(ChooseStrategy, SeveralLiteralsNeedSimd) {
  EXPECT_EQ(Choose("(kmalloc|kzalloc|vmalloc)\\(", /*simd=*/true), Strategy::kLiteralFirst);
  EXPECT_NE(Choose("(kmalloc|kzalloc|vmalloc)\\(", /*simd=*/false), Strategy::kLiteralFirst);
  EXPECT_EQ(Choose("kfree\\(\\w+\\)", /*simd=*/false), Strategy::kLiteralFirst);
}

// A finder that stops at every line for nothing is given up after a while. No
// line may be lost or reported twice where that happens.
TEST(LineMatcher, GivingUpAFinderLosesNoLines) {
  for (const std::string pattern : {"[a-z] [0-9]+;$", "\\A[a-z] [0-9]+;$"}) {
    SearchOptions options;
    options.pattern = pattern;
    const auto matcher = LineMatcher::Create(options);
    ASSERT_TRUE(matcher.ok()) << matcher.status();
    const RE2 alone(pattern);
    std::string text;
    std::vector<size_t> want;
    for (size_t i = 0; i < 1000; ++i) {
      // Every other line matches, so that no line can be skipped unnoticed.
      // The others have all that a finder can look for, but not at the end.
      const std::string line = i % 2 == 0 ? "x 12; x" : "x 12;";
      if (RE2::PartialMatch(line, alone)) want.push_back(text.size());
      text += line + "\n";
    }
    ASSERT_EQ(want.size(), 500u);
    std::vector<size_t> got;
    MatchWork work;
    (*matcher)->ForEachLine(text, /*exotic=*/false, work, [&](size_t begin, size_t) {
      got.push_back(begin);
      return true;
    });
    EXPECT_EQ(got, want) << pattern;
  }
}

// The longest line that trawl-ingest lets into the index.
constexpr size_t kLongLine = 256 << 10;

std::unique_ptr<LineMatcher> MatcherFor(const std::string& pattern, bool ignore_case = false) {
  SearchOptions options;
  options.pattern = pattern;
  options.ignore_case = ignore_case;
  auto matcher = LineMatcher::Create(options);
  EXPECT_TRUE(matcher.ok()) << matcher.status() << " for " << pattern;
  return *std::move(matcher);
}

// A line that patterns such as "Q.{900}Z" do not match. It has what a finder can
// look for, so that RE2 has to search it.
std::string LineToSearch(size_t size) {
  const std::string end = "ZQ" + std::string(100, 'x');
  return std::string(size - end.size(), 'x') + end;
}

struct LineAnswer {
  bool found = false;
  MatchWork work;
};

LineAnswer SearchLine(const LineMatcher& matcher, std::string_view line) {
  LineAnswer answer;
  matcher.ForEachLine(line, /*exotic=*/false, answer.work, [&](size_t begin, size_t end) {
    EXPECT_EQ(begin, 0u);
    EXPECT_EQ(end, line.size());
    answer.found = true;
    return true;
  });
  return answer;
}

// How a matcher cuts long lines: piece i goes from i * step to i * step + size.
struct Pieces {
  size_t size = 0;
  size_t step = 0;
};

// Seen from outside, by how much text RE2 gets.
Pieces PiecesOf(const LineMatcher& matcher, const std::string& line = LineToSearch(kLongLine)) {
  Pieces pieces;
  MatchWork work;
  matcher.ForEachLine(
      line, /*exotic=*/false, work,
      [](size_t, size_t) {
        ADD_FAILURE() << "this line should not match";
        return true;
      },
      [&] {
        if (work.regex_calls == 1) pieces.size = work.regex_bytes;
        return false;
      });
  EXPECT_GE(work.regex_calls, 2u) << "the pattern is too small for this test";
  if (work.regex_calls < 2) return pieces;
  // What RE2 gets twice is the overlaps, of which there is one less than pieces.
  pieces.step = pieces.size - (work.regex_bytes - line.size()) / (work.regex_calls - 1);
  return pieces;
}

TEST(LineMatcher, FindsTheLongestMatchWhereverALongLineIsCut) {
  // It is longest with characters of four bytes.
  std::string match = "Q";
  for (int i = 0; i < 900; ++i) match += "\xF0\x9F\x98\x80";
  match += "Z";
  for (const std::string pattern : {"Q.{900}Z", "(?:^|x)Q.{900}Z"}) {
    SCOPED_TRACE(pattern);
    const auto matcher = MatcherFor(pattern);
    const Pieces pieces = PiecesOf(*matcher);
    ASSERT_GT(pieces.size, match.size());
    const auto expect_found = [&](std::string line, size_t offset) {
      line.replace(offset, match.size(), match);
      const LineAnswer answer = SearchLine(*matcher, line);
      ASSERT_TRUE(answer.found) << "at " << offset;
      ASSERT_FALSE(answer.work.skipped_lines);
    };
    const std::string line = LineToSearch(kLongLine);
    expect_found(line, 0);
    expect_found(line, kLongLine - match.size());
    // The match begins or ends just where a piece does, or next to that.
    for (size_t begin = pieces.step; begin + pieces.size + match.size() < kLongLine; begin += pieces.step) {
      for (size_t near = 0; near <= 6; ++near) {
        expect_found(line, begin + near - 3);
        expect_found(line, begin + pieces.size + near - 3);
        expect_found(line, begin + pieces.size + near - 3 - match.size());
      }
      if (HasFatalFailure()) return;
    }
    // All the way across the end of the first piece.
    const std::string shorter = LineToSearch(2 * pieces.size);
    for (size_t offset = pieces.size - match.size() - 3; offset <= pieces.size + 3; ++offset) {
      expect_found(shorter, offset);
      if (HasFatalFailure()) return;
    }
  }
}

// What stands next to a match has to be what the line has there, and never the
// edge of a piece. Compares with RE2 on the whole line.
TEST(LineMatcher, SeesWhatSurroundsAPiece) {
  const std::string match = "Q" + std::string(900, 'a');
  size_t matching = 0;
  size_t others = 0;
  for (const std::string pattern :
       {"Q.{900}$", "^Q.{900}", "\\bQ.{900}", "Q.{900}\\b", "\\BQ.{900}", "Q.{900}\\B", "Q.{900}(?:$|Z)",
        "(?:^|\\W)Q.{900}", "\\AQ.{900}", "Q.{900}\\z", "(?-m)^Q.{900}", "(?-m)Q.{900}$", "Q\\C{900}\\b"}) {
    SCOPED_TRACE(pattern);
    const auto matcher = MatcherFor(pattern);
    const RE2 alone(pattern);
    const Pieces pieces = PiecesOf(*matcher);
    const std::string line = LineToSearch(2 * pieces.step + pieces.size - 50);
    for (const size_t border :
         {size_t{3}, pieces.step, 2 * pieces.step, pieces.size, pieces.size + pieces.step, line.size() - 3}) {
      for (const size_t before_border : {size_t{0}, match.size()}) {
        for (size_t near = 0; near <= 6; ++near) {
          if (border + near < before_border + 3) continue;
          const size_t offset = border + near - before_border - 3;
          const size_t end = offset + match.size();
          if (end > line.size()) continue;
          for (const char before : {'x', ' '}) {
            for (const char after : {'x', ' ', 'Z', '\xE9'}) {
              std::string changed = line;
              changed.replace(offset, match.size(), match);
              if (offset > 0) changed[offset - 1] = before;
              if (end < changed.size()) changed[end] = after;
              const bool want = RE2::PartialMatch(changed, alone);
              const LineAnswer answer = SearchLine(*matcher, changed);
              ASSERT_EQ(answer.found, want) << "at " << offset << " between '" << before << "' and '" << after << "'";
              ASSERT_FALSE(answer.work.skipped_lines);
              ++(want ? matching : others);
            }
          }
        }
      }
    }
  }
  EXPECT_GT(matching, 500u);
  EXPECT_GT(others, 500u);
}

TEST(LineMatcher, FindsAnEmptyMatchAtTheEdgeOfAPiece) {
  // Lines without a word boundary, and with nothing but word boundaries.
  const std::string blank(kLongLine, ' ');
  std::string mixed;
  while (mixed.size() < kLongLine) mixed += "x ";
  mixed += "x";
  const auto expect_one_place = [](const std::string& pattern, const std::string& line, auto change) {
    SCOPED_TRACE(pattern);
    const auto matcher = MatcherFor(pattern);
    const Pieces pieces = PiecesOf(*matcher, line);
    const size_t second = pieces.step;
    for (const size_t border : {second, pieces.size, 2 * second, second + pieces.size, line.size() - 3}) {
      for (size_t at = border - 3; at <= border + 2; ++at) {
        std::string changed = line;
        change(changed, at);
        const LineAnswer answer = SearchLine(*matcher, changed);
        EXPECT_TRUE(answer.found) << "at " << at;
        EXPECT_FALSE(answer.work.skipped_lines);
      }
    }
  };
  for (const std::string pattern : {"\\b(?:Q.{900}Z)?", "(?:Q.{900}Z)?\\b"}) {
    expect_one_place(pattern, blank, [](std::string& line, size_t at) { line[at] = 'x'; });
    // The only boundary is the one at `at`.
    expect_one_place(pattern, blank, [](std::string& line, size_t at) {
      std::fill(line.begin() + static_cast<ptrdiff_t>(at), line.end(), 'x');
    });
  }
  for (const std::string pattern : {"\\B(?:Q.{900}Z)?", "(?:Q.{900}Z)?\\B"}) {
    expect_one_place(pattern, mixed, [](std::string& line, size_t at) { line[at] = line[at - 1]; });
  }
}

TEST(LineMatcher, SearchesLongLinesOfAnyBytes) {
  std::mt19937 rng(1);
  std::vector<std::string> lines(8);
  for (size_t kind = 0; kind < lines.size(); ++kind) {
    std::string& line = lines[kind];
    while (line.size() < kLongLine) {
      // Characters of several bytes, whole and cut short, and plain garbage.
      const uint32_t r = static_cast<uint32_t>(rng());
      if (kind == 0) line += "\xC3\xA9";
      if (kind == 1) line += "\xF0\x9F\x98\x80";
      if (kind == 2) line += r % 997 == 0 ? "\xF0\x9F\x98" : "\xF0\x9F\x98\x80";
      if (kind == 3) line += r % 499 == 0 ? '\x80' : 'k';
      if (kind == 4) line += r % 1201 == 0 ? '\xFF' : 'K';
      if (kind == 5) line += r % 2 == 0 ? '\x80' : '\xBF';
      if (kind == 6) line += r % 50 == 0 ? '\0' : static_cast<char>('a' + r % 26);
      if (kind == 7) line += r % 256 == '\n' ? ' ' : static_cast<char>(r % 256);
    }
  }
  size_t matching = 0;
  size_t others = 0;
  for (const std::string pattern : {"^.{1000}", ".{1000}", ".{300}$", ".{999}\\z", "\\A.{999}", "[^a-j]{700}",
                                    "k.{900}k", "\\W{200}\\b", "(?i)k{900}", "(?i)[^k]{300}", "[^\\x00-\\x7F]{300}"}) {
    for (const bool ignore_case : {false, true}) {
      RE2::Options options(RE2::Quiet);
      options.set_case_sensitive(!ignore_case);
      options.set_never_nl(true);
      const RE2 alone(pattern, options);
      const auto matcher = MatcherFor(pattern, ignore_case);
      for (size_t kind = 0; kind < lines.size(); ++kind) {
        const bool want = RE2::PartialMatch(lines[kind], alone);
        const LineAnswer answer = SearchLine(*matcher, lines[kind]);
        EXPECT_EQ(answer.found, want) << pattern << " in line " << kind;
        EXPECT_FALSE(answer.work.skipped_lines) << pattern;
        ++(want ? matching : others);
      }
    }
  }
  EXPECT_GT(matching, 50u);
  EXPECT_GT(others, 50u);
}

// What the overlap relies on. The longest match has to be no longer than the
// program, except for a fixed string after "\\A", which RE2 keeps out of it.
TEST(LineMatcher, WithoutUnlimitedRepetitionNoMatchIsLongerThanTheProgram) {
  std::vector<std::string> texts;
  for (const char* unit :
       {"\xF0\x9F\x98\x80", "\xE4\xB8\xAD", "\xE2\x84\xAA", "\xC5\xBF", "\xC3\xA9", "k", "S", "ab", "1", " ", "\xFF"}) {
    std::string text;
    while (text.size() < 4600) text += unit;
    texts.push_back(text);
    texts.push_back("Q" + text);
    texts.push_back(std::string(500, 'q') + text);
  }
  size_t longest_seen = 0;
  for (const std::string pattern : {".",
                                    ".{200}",
                                    ".{0,1000}",
                                    "^.{200}$",
                                    ".{1,500}?.{500}",
                                    "(?s).{1000}",
                                    "\\C{1000}",
                                    "\\w{1000}",
                                    "\\W{300}",
                                    "\\pL{13}",
                                    "\\PL{13}",
                                    "\\p{Han}{200}",
                                    "[[:^ascii:]]{700}",
                                    "[^a]{1000}",
                                    "[\\x{1F600}-\\x{1F64F}]{1000}",
                                    "(?i)k{1000}",
                                    "(?i)s{0,1000}",
                                    "(?i:[k-s]){300}",
                                    "[sS]{500}|x",
                                    "(ab|a|b){1000}",
                                    "(?:(?:a?b?){10}){10}",
                                    "((.{10}){10}){10}",
                                    "(?:.?){1000}",
                                    "(?:\\b.?\\B?){300}",
                                    "(?:.{500}|.{499}|k){2}",
                                    "Q?.{900}",
                                    "\\A.{1000}",
                                    "\\Aq{500}.{500}",
                                    "\\Aqqqqqqqqqq.{900}",
                                    "(?-m)^qqqqqqqqqq.{900}",
                                    "^qqqqqqqqqq.{900}",
                                    "\\Akkkkkkkkkk"}) {
    for (const bool ignore_case : {false, true}) {
      const auto matcher = MatcherFor(pattern, ignore_case);
      ASSERT_FALSE(matcher->plan().unbounded) << pattern;
      RE2::Options options(RE2::Quiet);
      options.set_never_nl(true);
      options.set_case_sensitive(!ignore_case);
      const std::string searched = (matcher->plan().line_by_line ? "" : "(?m)") + pattern;
      const auto program_size = static_cast<size_t>(RE2(searched, options).ProgramSize());
      const size_t fixed_start = matcher->plan().line_by_line ? pattern.size() : 0;
      options.set_longest_match(true);
      const RE2 longest(searched, options);
      for (const std::string& text : texts) {
        absl::string_view match;
        if (!longest.Match(text, 0, text.size(), RE2::UNANCHORED, &match, 1)) continue;
        EXPECT_LE(match.size(), program_size + fixed_start) << pattern;
        longest_seen = std::max(longest_seen, match.size());
      }
    }
  }
  EXPECT_EQ(longest_seen, 4000u);
}

// RE2 does not count such a start as part of the program.
TEST(LineMatcher, AFixedStartMayBeLongerThanTheProgram) {
  const std::string start(4000, 'a');
  const auto matcher = MatcherFor("\\A" + start + ".{80}Z");
  std::string line = start + std::string(80, 'b') + "Z" + LineToSearch(2 << 20);
  EXPECT_TRUE(SearchLine(*matcher, line).found);
  line[start.size() + 80] = 'z';
  const LineAnswer none = SearchLine(*matcher, line);
  EXPECT_FALSE(none.found);
  EXPECT_FALSE(none.work.skipped_lines);
  EXPECT_GT(none.work.regex_calls, 1u);
}

// Two patterns with matches that are too long for the pieces to overlap by: one
// has no longest match, and one has a program of over half a piece.
TEST(LineMatcher, LeavesOutALineOnlyIfNoPieceHasAMatch) {
  for (const std::string pattern : {"Q.{900}y*Z", "Q.{1000}.{100}Z"}) {
    SCOPED_TRACE(pattern);
    const auto matcher = MatcherFor(pattern);
    const std::string line = LineToSearch(kLongLine);
    for (int again = 0; again < 2; ++again) {
      const LineAnswer none = SearchLine(*matcher, line);
      EXPECT_FALSE(none.found);
      EXPECT_TRUE(none.work.skipped_lines);
    }
    // One of up to half a piece is found wherever it is.
    const std::string match = "Q" + std::string(1100, 'y') + "Z";
    for (size_t offset = 0; offset + match.size() <= line.size(); offset += 997) {
      std::string with_match = line;
      with_match.replace(offset, match.size(), match);
      const LineAnswer answer = SearchLine(*matcher, with_match);
      ASSERT_TRUE(answer.found) << "at " << offset;
      ASSERT_FALSE(answer.work.skipped_lines);
    }
    // RE2 may be given this one as a whole, which leaves no doubt.
    const LineAnswer short_line = SearchLine(*matcher, LineToSearch(8 << 10));
    EXPECT_FALSE(short_line.found);
    EXPECT_FALSE(short_line.work.skipped_lines);
    EXPECT_EQ(short_line.work.regex_calls, 1u);
  }
}

TEST(LineMatcher, NeverGivesRe2TooMuchAtOnce) {
  RE2::Options options(RE2::Quiet);
  options.set_never_nl(true);
  for (const std::string pattern : {"Q.{300}Z", "Q.{900}Z", "Q.{900}y*Z", "Q.{1000}.{800}Z"}) {
    SCOPED_TRACE(pattern);
    const auto matcher = MatcherFor(pattern);
    const auto program_size = static_cast<size_t>(RE2("(?m)" + pattern, options).ProgramSize());
    const Pieces pieces = PiecesOf(*matcher);
    EXPECT_LE(pieces.size * program_size, kMaxRegexWork);
    EXPECT_GT((pieces.size + 1) * program_size, kMaxRegexWork) << "smaller than needed";
    EXPECT_GE(pieces.step, pieces.size / 2) << "reads most of the line more than twice";
  }
}

TEST(LineMatcher, CanStopWithinALine) {
  const auto matcher = MatcherFor("Q.{900}Z|N");
  const std::string text = "N\n" + LineToSearch(kLongLine) + "\nN\n";
  for (const int stop_at : {1, 2, 5}) {
    int asked = 0;
    std::vector<size_t> found;
    MatchWork work;
    matcher->ForEachLine(
        text, /*exotic=*/false, work,
        [&](size_t begin, size_t) {
          found.push_back(begin);
          return true;
        },
        [&] { return ++asked == stop_at; });
    EXPECT_EQ(asked, stop_at);
    EXPECT_EQ(found, std::vector<size_t>{0});
    EXPECT_FALSE(work.skipped_lines) << "it cannot know that yet";
  }
}

}  // namespace
}  // namespace trawl
