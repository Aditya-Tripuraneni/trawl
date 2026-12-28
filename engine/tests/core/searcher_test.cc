#include "core/searcher.h"

#include <algorithm>
#include <atomic>
#include <cstddef>
#include <cstring>
#include <random>
#include <set>
#include <thread>

#include "absl/crc/crc32c.h"
#include "core/trigram_query.h"
#include "re2/re2.h"
#include "test_util.h"

namespace trawl {
namespace {

using testing::BuildAndOpen;
using testing::Doc;
using testing::TempDir;

// The definition of a correct answer: split every file into lines and run RE2
// on each of them.
std::vector<std::pair<uint32_t, uint32_t>> FullScan(const std::vector<Doc>& docs, const SearchOptions& o) {
  RE2::Options options(RE2::Quiet);
  options.set_case_sensitive(!o.ignore_case);
  options.set_literal(o.literal);
  options.set_never_nl(true);
  const RE2 re(o.pattern, options);
  std::vector<std::pair<uint32_t, uint32_t>> hits;
  for (uint32_t id = 0; id < docs.size(); ++id) {
    const std::string& text = docs[id].content;
    uint32_t number = 0;
    for (size_t pos = 0; pos < text.size();) {
      size_t end = text.find('\n', pos);
      if (end == std::string::npos) end = text.size();
      ++number;
      if (RE2::PartialMatch(absl::string_view(text).substr(pos, end - pos), re)) hits.emplace_back(id, number);
      pos = end + 1;
    }
  }
  return hits;
}

std::vector<std::pair<uint32_t, uint32_t>> Lines(const SearchResult& r) {
  std::vector<std::pair<uint32_t, uint32_t>> out;
  for (const FileMatch& f : r.files) {
    for (const LineMatch& l : f.lines) out.emplace_back(f.doc, l.number);
  }
  std::sort(out.begin(), out.end());
  return out;
}

SearchOptions Everything(std::string pattern) {
  SearchOptions o;
  o.pattern = std::move(pattern);
  o.max_files = 1000000;
  o.max_lines_per_file = 1000000;
  return o;
}

void ExpectSameAsFullScan(const Segment& segment, const std::vector<Doc>& docs, const SearchOptions& o) {
  const auto want = FullScan(docs, o);
  const auto got = Search(segment, o);
  ASSERT_TRUE(got.ok()) << got.status() << " for " << o.pattern;
  ASSERT_EQ(Lines(*got), want) << "pattern: " << o.pattern << (o.ignore_case ? " (ignoring case)" : "")
                               << (o.literal ? " (literal)" : "");
  ASSERT_EQ(got->lines_matched, want.size()) << o.pattern;
}

TEST(Searcher, LineNumbersAndRanges) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "a.c", "one\ntwo foo foo\n\nfoo\n"}});
  const auto r = Search(*segment, Everything("foo"));
  ASSERT_TRUE(r.ok());
  ASSERT_EQ(r->files.size(), 1u);
  EXPECT_EQ(r->files[0].matching_lines, 2u);
  ASSERT_EQ(r->files[0].lines.size(), 2u);
  EXPECT_EQ(r->files[0].lines[0].number, 2u);
  EXPECT_EQ(r->files[0].lines[0].text, "two foo foo");
  EXPECT_EQ(r->files[0].lines[0].ranges, (std::vector<ByteRange>{{4, 7}, {8, 11}}));
  EXPECT_EQ(r->files[0].lines[1].number, 4u);
}

TEST(Searcher, NoPhantomLastLine) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "0", ""},    {"r", "1", "\n"},    {"r", "2", "a"},
                                 {"r", "3", "a\n"}, {"r", "4", "a\n\n"}, {"r", "5", "\n\na"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"^$", "$", "^", "x*", "a", "^a$", "\\A", "\\z", "\\B"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
  }
}

TEST(Searcher, InvalidUtf8) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "a", "ab\xFF\xFE cd\nabc\n\xC3"}, {"r", "b", std::string("a\0b\n", 4)}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"ab", "a.c", "ab.*cd", "[^x]", "c$", "a.b"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
  }
}

TEST(Searcher, KelvinSign) {
  TempDir dir;
  const std::vector<Doc> docs = {
      {"r", "a", "kmalloc\n"}, {"r", "b", "\xE2\x84\xAAMALLOC\n"}, {"r", "c", "ma\xC5\xBFk\n"}, {"r", "d", "MASK\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"kmalloc", "mask", "ma[s]k", "\xE2\x84\xAAmalloc"}) {
    SearchOptions o = Everything(p);
    ExpectSameAsFullScan(*segment, docs, o);
    o.ignore_case = true;
    ExpectSameAsFullScan(*segment, docs, o);
    if (std::string_view(p) != "ma[s]k") {
      o.literal = true;
      ExpectSameAsFullScan(*segment, docs, o);
    }
  }
}

// RE2 reads "[sS]" as an "s" that ignores case. If it then merges that with an
// alternative, the result also matches the variants of "s" outside ASCII.
TEST(Searcher, ClassOfOneLetterInBothCases) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "long s", "\xC5\xBFystem_call\n"},
                                 {"r", "kelvin",
                                  "\xE2\x84\xAA"
                                  "elvin_sign\n"},
                                 {"r", "ascii", "System_call Kelvin_sign\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* pattern :
       {"(?:[sS]|N)ystem_call", "(?:[Kk]|N)elvin_sign", "([sS]|[N])y", "[N]|[s\\x53]", "[sS]ystem", "[kK\\n]|N"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(pattern));
  }
  EXPECT_EQ(Search(*segment, Everything("(?:[sS]|N)ystem_call"))->files.size(), 2);
}

TEST(Searcher, SyntaxThatOnlyLooksLikeARepetitionOrNamedClass) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "a", "abc{02}d\n"},
                                 {"r", "b", "abccd\n"},
                                 {"r", "c", "abc\n"},
                                 {"r", "d", "abc{01}\n"},
                                 {"r", "e", "ab\n"},
                                 {"r", "f", "abc{00}\n"},
                                 {"r", "g", "abc{2,03}d\n"},
                                 {"r", "h", "[a\n"},
                                 {"r", "i", "b]cde\n"},
                                 {"r", "j", "aaa{9876543210}\n"},
                                 {"r", "k", "aaa{2,9876543210}\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"abc{02}d", "abc{01}", "abc{00}", "abc{2,03}d", "abc{0}", "[[:]a|b]cde", "a{9876543210}",
                        "aaa{2,9876543210}"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
  }
}

TEST(Searcher, SeveralAssertionsAtOneEnd) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "a", "-\na-\na\na-b\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"-(\\b$)", "-($\\b)", "a(\\b$)", "(^\\b)-", "(\\b^)-", "-\\b$", "(^\\b)a", "a(^)", "($)a"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
  }
}

TEST(Searcher, NothingMatchesANewline) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "a", "ab\ncd\nabcd\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"b\\nc", "b\nc", "b\\s*c", "b[^x]*c", "(?s)b.*c", "b\\Cc", "b\\C*c", "b[\\n]c", "(?-m)^cd$"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
  }
  SearchOptions o = Everything("b\nc");
  o.literal = true;
  ExpectSameAsFullScan(*segment, docs, o);
}

TEST(Searcher, TopKKeepsExactTotals) {
  TempDir dir;
  std::vector<Doc> docs;
  for (int i = 0; i < 100; ++i) docs.push_back({"r", "f" + std::to_string(i), "foo\nfoo\nbar\nfoo\n"});
  auto segment = BuildAndOpen(dir, docs);
  SearchOptions o;
  o.pattern = "foo";
  o.max_files = 3;
  o.max_lines_per_file = 2;
  const auto r = Search(*segment, o);
  ASSERT_TRUE(r.ok());
  EXPECT_EQ(r->files.size(), 3u);
  EXPECT_EQ(r->files[0].lines.size(), 2u);
  EXPECT_EQ(r->files[0].matching_lines, 3u);
  EXPECT_EQ(r->files_matched, 100u);
  EXPECT_EQ(r->lines_matched, 300u);
}

TEST(Searcher, LargeResultsStopCarryingLines) {
  TempDir dir;
  std::vector<Doc> docs;
  std::string text;
  for (int i = 0; i < 1000; ++i) text += "foo" + std::string(500, 'x') + "\n";
  for (int i = 0; i < 20; ++i) docs.push_back({"r", "f" + std::to_string(i), text});
  auto segment = BuildAndOpen(dir, docs);
  const auto r = Search(*segment, Everything("foo"));
  ASSERT_EQ(r->files.size(), 20u) << "every file is still listed";
  EXPECT_EQ(r->files.front().lines.size(), 1000u);
  EXPECT_TRUE(r->files.back().lines.empty());
  EXPECT_EQ(r->files.back().matching_lines, 1000u);
}

// Whoever receives an answer keeps an object for every line and every range, and
// there can be a hundred times more of those than there is text.
TEST(Searcher, LinesAndRangesCountTowardsTheSizeOfAnAnswer) {
  TempDir dir;
  std::string empty(1000, '\n');
  std::string dense;
  for (int i = 0; i < 1000; ++i) dense += "a a a a a a a a a a a a a a a a a a a a a a a a a a a a a a a a\n";
  std::vector<Doc> docs;
  for (int i = 0; i < 40; ++i) docs.push_back({"r", "empty" + std::to_string(i), empty});
  for (int i = 0; i < 40; ++i) docs.push_back({"r", "dense" + std::to_string(i), dense});
  auto segment = BuildAndOpen(dir, docs);
  const auto files_with_lines = [&](const std::string& pattern) {
    const auto r = Search(*segment, Everything(pattern));
    EXPECT_EQ(r->files.size(), 40u);
    return std::count_if(r->files.begin(), r->files.end(), [](const auto& f) { return !f.lines.empty(); });
  };
  EXPECT_EQ(files_with_lines("^$"), 17) << "at 128 bytes for each line and 2 MiB in all";
  EXPECT_EQ(files_with_lines("a"), 3) << "at 16 bytes more for each of the 32 ranges of a line";
}

TEST(Searcher, Filters) {
  TempDir dir;
  auto segment =
      BuildAndOpen(dir, {{"linux", "mm/slab.c", "foo"}, {"linux", "mm/slab.h", "foo"}, {"go", "slab.c", "foo"}});
  const auto count = [&](std::string repo, std::string path) {
    SearchOptions o = Everything("foo");
    o.repo_filter = std::move(repo);
    o.path_filter = std::move(path);
    return Search(*segment, o)->files_matched;
  };
  EXPECT_EQ(count("", ""), 3u);
  EXPECT_EQ(count("linux", ""), 2u);
  EXPECT_EQ(count("", "\\.c$"), 2u);
  EXPECT_EQ(count("^linux$", "\\.c$"), 1u);
}

TEST(Searcher, Ranking) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {
                                       {"r", "a/substring.c", "x = my_kfree_thing;\n"},
                                       {"r", "a/call.c", "\tkfree(p);\n"},
                                       {"r", "a/definition.c", "void kfree(const void *p)\n{\n"},
                                       {"r", "a/kfree.c", "\tkfree(p);\n"},
                                   });
  const auto r = Search(*segment, Everything("kfree"));
  ASSERT_TRUE(r.ok());
  std::vector<std::string> order;
  for (const auto& f : r->files) order.push_back(f.path);
  EXPECT_EQ(order, (std::vector<std::string>{"a/definition.c", "a/kfree.c", "a/call.c", "a/substring.c"}));
}

TEST(Searcher, EqualScoresOrderByRepoThenPath) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"b", "x", "foo"}, {"a", "y", "foo"}, {"a", "x", "foo"}});
  const auto r = Search(*segment, Everything("foo"));
  ASSERT_EQ(r->files.size(), 3u);
  EXPECT_EQ(r->files[0].repo + r->files[0].path, "ax");
  EXPECT_EQ(r->files[1].repo + r->files[1].path, "ay");
  EXPECT_EQ(r->files[2].repo + r->files[2].path, "bx");
}

TEST(Searcher, CutsLongLinesBetweenCharacters) {
  TempDir dir;
  std::string line(kMaxLineBytes - 1, 'x');
  line += "\xC3\xA9 end";
  auto segment = BuildAndOpen(dir, {{"r", "a", line}});
  const auto r = Search(*segment, Everything("x+|end"));
  ASSERT_EQ(r->files.size(), 1u);
  const LineMatch& l = r->files[0].lines[0];
  EXPECT_TRUE(l.truncated);
  EXPECT_EQ(l.text, line.substr(0, kMaxLineBytes - 1));
  EXPECT_EQ(l.ranges, (std::vector<ByteRange>{{0, kMaxLineBytes - 1}}));
}

TEST(Searcher, BadPatternsAreInvalidArguments) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "a", "foo"}});
  const auto code = [&](auto change) {
    SearchOptions o = Everything("foo");
    change(o);
    return Search(*segment, o).status().code();
  };
  using enum absl::StatusCode;
  EXPECT_EQ(code([](auto& o) { o.pattern = "a("; }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.pattern = "a)(b"; }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.pattern = ""; }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.pattern = "\xFF"; }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.pattern = std::string(kMaxPatternBytes + 1, 'a'); }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.repo_filter = "["; }), kInvalidArgument);
  EXPECT_EQ(code([](auto& o) { o.path_filter = "["; }), kInvalidArgument);
  EXPECT_EQ(code([](auto&) {}), kOk);
}

TEST(Searcher, StopsWhenCancelledOrOutOfTime) {
  TempDir dir;
  std::vector<Doc> docs;
  for (int i = 0; i < 1000; ++i) docs.push_back({"r", std::to_string(i), std::string(5000, 'x') + "foo\n"});
  auto segment = BuildAndOpen(dir, docs);
  int asked = 0;
  const auto cancelled = Search(*segment, Everything("foo"), [&] { return ++asked == 3; });
  EXPECT_EQ(cancelled.status().code(), absl::StatusCode::kCancelled);
  EXPECT_EQ(asked, 3);

  SearchOptions o = Everything("foo");
  o.stop_at = std::chrono::steady_clock::now();
  const auto late = Search(*segment, o);
  ASSERT_TRUE(late.ok());
  EXPECT_TRUE(late->incomplete);
  EXPECT_LT(late->files_matched, 1000u);
  EXPECT_FALSE(Search(*segment, Everything("foo"))->incomplete);
}

TEST(Searcher, SharingTheWorkChangesNothing) {
  TempDir dir;
  std::vector<Doc> docs;
  std::string big;
  for (int i = 0; i < 20000; ++i) big += "a foo in a big file\n";
  for (int i = 0; i < 3000; ++i) {
    docs.push_back({"r", std::to_string(i), i % 500 == 7 ? big : i % 3 ? "x\nfoo\n" : "nothing\n"});
  }
  auto segment = BuildAndOpen(dir, docs);
  // Every part on a thread of its own.
  const auto search_with_threads = [&](const SearchOptions& o, const std::function<bool()>& cancelled) {
    const auto search = Prepare(*segment, o, cancelled);
    EXPECT_TRUE(search.ok()) << search.status();
    EXPECT_GT((*search)->parts(), 10u);
    std::vector<std::thread> threads;
    for (size_t i = 0; i < (*search)->parts(); ++i) threads.emplace_back([&, i] { (*search)->SearchPart(i); });
    for (std::thread& t : threads) t.join();
    return (*search)->Finish();
  };
  for (const char* p : {"foo", "f[a-z]+", "[a-z]"}) {
    SearchOptions o;
    o.pattern = p;
    const auto alone = Search(*segment, o);
    const auto shared = search_with_threads(o, {});
    ASSERT_TRUE(alone.ok() && shared.ok());
    EXPECT_EQ(shared->files_matched, alone->files_matched);
    EXPECT_EQ(shared->lines_matched, alone->lines_matched);
    EXPECT_EQ(shared->work.chunks_scanned, alone->work.chunks_scanned);
    EXPECT_EQ(shared->work.bytes_scanned, alone->work.bytes_scanned);
    EXPECT_EQ(shared->work.regex_calls, alone->work.regex_calls);
    EXPECT_EQ(shared->work.regex_bytes, alone->work.regex_bytes);
    EXPECT_EQ(shared->files_scanned, alone->files_scanned);
    ASSERT_EQ(shared->files.size(), alone->files.size());
    for (size_t i = 0; i < alone->files.size(); ++i) {
      EXPECT_EQ(shared->files[i].doc, alone->files[i].doc);
      EXPECT_EQ(shared->files[i].matching_lines, alone->files[i].matching_lines);
    }
  }
  std::atomic<int> asked = 0;
  EXPECT_EQ(search_with_threads(Everything("[a-z]"), [&] { return ++asked > 5; }).status().code(),
            absl::StatusCode::kCancelled);
}

TEST(Searcher, RefusesPatternsThatNeedTooMuchMemory) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "foo\n"}});
  EXPECT_EQ(Search(*segment, Everything("(\\pL{100}){10}")).status().code(), absl::StatusCode::kInvalidArgument);
}

// These compile, but searching a single chunk for them could take seconds.
TEST(Searcher, RefusesPatternsThatAreTooComplex) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "foo\n"}});
  const std::string complex = "^[\\pL\\pN]{0,100}$";
  EXPECT_EQ(Search(*segment, Everything(complex)).status().code(), absl::StatusCode::kInvalidArgument);
  SearchOptions o = Everything("foo");
  o.path_filter = complex;
  EXPECT_EQ(Search(*segment, o).status().code(), absl::StatusCode::kInvalidArgument);
  o.path_filter = "";
  o.repo_filter = complex;
  EXPECT_EQ(Search(*segment, o).status().code(), absl::StatusCode::kInvalidArgument);
}

// What "Q.{900}Z" and the like do not match, but the index cannot rule out. RE2
// gets a line of this length in many pieces.
std::string LongLine() { return std::string(256 << 10, 'x') + "ZQ" + std::string(100, 'x'); }

TEST(Searcher, FindsLongLinesWithLargePatterns) {
  TempDir dir;
  const std::string matching = LongLine() + "Q" + std::string(900, 'y') + "Z";
  const std::vector<Doc> docs = {{"r", "a", "short\n" + LongLine() + "\n" + matching + "\nshort\n"},
                                 {"r", "b", matching},
                                 {"r", "c", "short\n"}};
  auto segment = BuildAndOpen(dir, docs);
  for (const char* pattern : {"^.{200}", "^.{200}$", ".{1000}", "Q.{900}Z", "Q.{900}Z$", "^Q.{900}Z", "yZ|Q.{900}Q"}) {
    const SearchOptions o = Everything(pattern);
    ExpectSameAsFullScan(*segment, docs, o);
    EXPECT_FALSE(Search(*segment, o)->incomplete) << pattern;
  }
}

// RE2 would need too long to search the line as a whole, and as a match can have
// any length, searching it in pieces does not tell whether there is one.
TEST(Searcher, LeavesOutLinesTooLongForAComplexPattern) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "a needle\n" + LongLine() + "\nneedle\n"}});
  const auto r = Search(*segment, Everything("Q.{900}y*Z|needle"));
  ASSERT_TRUE(r.ok()) << r.status();
  EXPECT_EQ(r->lines_matched, 2u);
  EXPECT_TRUE(r->incomplete);

  const auto simple = Search(*segment, Everything("x{20}y*|needle"));
  ASSERT_TRUE(simple.ok()) << simple.status();
  EXPECT_EQ(simple->lines_matched, 3u);
  EXPECT_FALSE(simple->incomplete);
}

TEST(Searcher, CountsItsWork) {
  TempDir dir;
  const std::string text = "one foo\ntwo\nthree foo bar\n";
  auto segment = BuildAndOpen(dir, {{"r", "a", text}, {"r", "b", "nothing\n"}});
  const auto work = [&](const char* pattern) { return Search(*segment, Everything(pattern))->work; };
  const SearchWork literal = work("foo");
  EXPECT_EQ(literal.chunks_scanned, 1u);
  EXPECT_EQ(literal.bytes_scanned, text.size());
  EXPECT_EQ(literal.regex_calls, 0u);
  EXPECT_EQ(literal.regex_bytes, 0u);
  // Only the two lines that have the literal in them need RE2.
  const SearchWork regex = work("foo.*bar");
  EXPECT_EQ(regex.chunks_scanned, 1u);
  EXPECT_EQ(regex.regex_calls, 2u);
  EXPECT_EQ(regex.regex_bytes, std::strlen("one foo") + std::strlen("three foo bar"));
}

TEST(Searcher, ChecksForCancellationWithinALargeFile) {
  TempDir dir;
  std::string content;
  while (content.size() < 5 << 20) content += "nothing to see on this line\n";
  auto segment = BuildAndOpen(dir, {{"r", "p", content}});
  int asked = 0;
  // A pattern without trigrams, so that all of the file is searched.
  const auto r = Search(*segment, Everything("[0-9]"), [&] { return ++asked == 4; });
  EXPECT_EQ(r.status().code(), absl::StatusCode::kCancelled);
}

// RE2 gives up on its automaton for kSlowPattern, and then needs about a second
// for each megabyte of this text. Nothing in it matches.
std::string SlowText(size_t size) {
  std::mt19937 rng(1);
  std::string text;
  while (text.size() < size) {
    for (int i = 0; i < 88; ++i) text += "abcdefghijklmnopq "[rng() % 18];
    text += "!\n";
  }
  return text;
}
constexpr char kSlowPattern[] = "[a-h][^!]{100}!";

TEST(Searcher, KeepsTheTimeLimitWithinALargeFile) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", SlowText(4 << 20)}});
  SearchOptions o = Everything(kSlowPattern);
  const auto start = std::chrono::steady_clock::now();
  o.stop_at = start + std::chrono::milliseconds(50);
  const auto r = Search(*segment, o);
  ASSERT_TRUE(r.ok());
  EXPECT_TRUE(r->incomplete);
  EXPECT_LT(std::chrono::steady_clock::now() - start, std::chrono::milliseconds(700));
}

TEST(Searcher, KeepsTheTimeLimitWithinALongLine) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", LongLine() + "\n"}});
  SearchOptions o = Everything("Q.{900}Z");
  EXPECT_GT(Search(*segment, o)->work.regex_calls, 10u);

  // Asked before the part, before its only chunk, and then after each piece of
  // the line.
  int asked = 0;
  EXPECT_EQ(Search(*segment, o, [&] { return ++asked == 4; }).status().code(), absl::StatusCode::kCancelled);
  EXPECT_EQ(asked, 4);

  o.stop_at = std::chrono::steady_clock::now() + std::chrono::seconds(1);
  asked = 0;
  const auto late = Search(*segment, o, [&] {
    if (++asked == 4) std::this_thread::sleep_until(*o.stop_at);
    return false;
  });
  ASSERT_TRUE(late.ok());
  EXPECT_TRUE(late->incomplete);
  EXPECT_EQ(late->work.regex_calls, 2u);
}

TEST(Searcher, KeepsTheTimeLimitWhileShowingALongLine) {
  TempDir dir;
  const std::string match = "Q" + std::string(900, 'y') + "Z";
  auto segment = BuildAndOpen(dir, {{"r", "p", LongLine() + match + "\n" + match + "\n"}});
  SearchOptions o = Everything("Q.{900}Z");
  o.stop_at = std::chrono::steady_clock::now() + std::chrono::seconds(1);
  bool searched = false;
  const auto search = Prepare(*segment, o, [&] {
    if (searched) std::this_thread::sleep_until(*o.stop_at);
    return false;
  });
  ASSERT_TRUE(search.ok());
  ASSERT_EQ((*search)->parts(), 1u);
  ASSERT_TRUE((*search)->SearchPart(0));
  searched = true;
  const auto r = (*search)->Finish();
  ASSERT_TRUE(r.ok());
  EXPECT_EQ(r->lines_matched, 2u);
  ASSERT_EQ(r->files.size(), 1u) << "a file is still worth naming";
  EXPECT_TRUE(r->files[0].lines.empty()) << "finding the first line again takes too long";
  EXPECT_TRUE(r->incomplete);
}

// The first match can be far into a large file. RE2 has found it once already and
// need not go through everything before it again.
TEST(Searcher, ShowsAFileFromItsFirstMatchOn) {
  TempDir dir;
  const std::string text = SlowText(512 << 10);
  auto segment = BuildAndOpen(dir, {{"r", "p", text + "a needle\n"}});
  const auto search = Prepare(*segment, Everything("needle|" + std::string(kSlowPattern)));
  ASSERT_TRUE(search.ok());
  ASSERT_EQ((*search)->parts(), 1u);
  const auto begun = std::chrono::steady_clock::now();
  ASSERT_TRUE((*search)->SearchPart(0));
  const auto searched = std::chrono::steady_clock::now();
  const auto r = (*search)->Finish();
  const auto shown = std::chrono::steady_clock::now();
  ASSERT_TRUE(r.ok());
  ASSERT_EQ(r->files.size(), 1u);
  ASSERT_EQ(r->files[0].lines.size(), 1u);
  EXPECT_EQ(r->files[0].lines[0].text, "a needle");
  EXPECT_EQ(r->files[0].lines[0].number, 1u + std::count(text.begin(), text.end(), '\n'));
  EXPECT_LT(shown - searched, (searched - begun) / 4);
}

// Finding all matches of a line can take RE2 far longer than finding out that
// there is one, so a search can be cancelled at any of them.
TEST(Searcher, NoticesCancellationWhileShowingMatches) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "foo foo foo\nfoo foo foo\n"}, {"r", "q", "foo\n"}});
  for (const int last : {1, 2, 3, 6, 9}) {
    bool searched = false;
    int asked = 0;
    const auto search = Prepare(*segment, Everything("foo"), [&] { return searched && ++asked == last; });
    ASSERT_TRUE(search.ok());
    ASSERT_EQ((*search)->parts(), 1u);
    ASSERT_TRUE((*search)->SearchPart(0));
    searched = true;
    EXPECT_EQ((*search)->Finish().status().code(), absl::StatusCode::kCancelled) << last;
    EXPECT_EQ(asked, last) << "goes on after it was cancelled";
  }
}

TEST(Searcher, KeepsWhatItFoundInAFileBeforeTheTimeRanOut) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "a needle\n" + SlowText(1 << 20)}});
  SearchOptions o = Everything("needle|" + std::string(kSlowPattern));
  o.stop_at = std::chrono::steady_clock::now() + std::chrono::seconds(1);
  // Lets the time run out after the first chunk of the file.
  int asked = 0;
  const auto r = Search(*segment, o, [&] {
    if (++asked == 3) std::this_thread::sleep_until(*o.stop_at);
    return false;
  });
  ASSERT_TRUE(r.ok());
  EXPECT_TRUE(r->incomplete);
  EXPECT_EQ(r->files_scanned, 1u);
  EXPECT_EQ(r->lines_matched, 1u);
  ASSERT_EQ(r->files.size(), 1u);
  ASSERT_EQ(r->files[0].lines.size(), 1u);
  EXPECT_EQ(r->files[0].lines[0].text, "a needle");
}

// Before RE2 finds each "a" to highlight, it follows the other branch to the
// end of the line, which takes milliseconds. The time is over before the text
// has been searched, so nothing may be highlighted any more.
TEST(Searcher, KeepsTheTimeLimitWhileHighlighting) {
  TempDir dir;
  std::string text;
  for (int i = 0; i < 200; ++i) text += std::string(1000, 'a') + "\n";
  auto segment = BuildAndOpen(dir, {{"r", "p", text}});
  SearchOptions o = Everything("(?:(?:(?:.)?){1000})*Z|a");
  o.stop_at = std::chrono::steady_clock::now() + std::chrono::milliseconds(50);
  const auto r = Search(*segment, o);
  ASSERT_TRUE(r.ok());
  EXPECT_TRUE(r->incomplete);
  ASSERT_EQ(r->files.size(), 1u);
  EXPECT_FALSE(r->files[0].lines.empty()) << "a line is still worth showing";
  for (const LineMatch& line : r->files[0].lines) EXPECT_TRUE(line.ranges.empty());
}

TEST(Searcher, SaysSoWhenLinesAreMissingForLackOfTime) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "a", "foo\n"}, {"r", "b", "foo\n"}, {"r", "c", "foo\n"}});
  SearchOptions o = Everything("foo");
  o.stop_at = std::chrono::steady_clock::now() + std::chrono::seconds(1);
  bool searched = false;
  const auto search = Prepare(*segment, o, [&] {
    if (searched) std::this_thread::sleep_until(*o.stop_at);
    return false;
  });
  ASSERT_TRUE(search.ok());
  for (size_t i = 0; i < (*search)->parts(); ++i) ASSERT_TRUE((*search)->SearchPart(i));
  searched = true;
  const auto r = (*search)->Finish();
  ASSERT_TRUE(r.ok());
  EXPECT_EQ(r->files_matched, 3u);
  ASSERT_EQ(r->files.size(), 3u) << "a file is still worth naming";
  EXPECT_EQ(r->files[0].lines.size(), 1u);
  EXPECT_EQ(r->files[1].lines.size(), 0u);
  EXPECT_TRUE(r->incomplete);
}

TEST(Searcher, NoticesTheTimeLimitEvenIfAFilterLeavesNothingToSearch) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "a", "foo\n"}, {"r", "b", "foo\n"}});
  SearchOptions o = Everything("foo");
  o.path_filter = "nothing";
  o.stop_at = std::chrono::steady_clock::now();
  const auto r = Search(*segment, o);
  ASSERT_TRUE(r.ok());
  EXPECT_TRUE(r->incomplete);
}

// RE2 simplifies patterns further if told that groups do not matter, and these
// then behave differently.
TEST(Searcher, GroupsKeepTheirMeaning) {
  TempDir dir;
  const std::vector<Doc> docs = {{"r", "p", "\xE0\x80\xAF\n"}, {"r", "q", "{}\n"}};
  auto segment = BuildAndOpen(dir, docs);
  SearchOptions o = Everything("([A-Z])|[^A-Z]");
  o.ignore_case = true;
  ExpectSameAsFullScan(*segment, docs, o);
  const auto r = Search(*segment, Everything("{((s?.?)*?)*"));
  ASSERT_TRUE(r.ok());
  EXPECT_EQ(r->files.at(0).lines.at(0).ranges, (std::vector<ByteRange>{{0, 1}}));
}

TEST(Searcher, HighlightsMatchesThatCrossTheCut) {
  TempDir dir;
  const std::string start(kMaxLineBytes - 2, '.');
  auto segment = BuildAndOpen(dir, {{"r", "p", start + "foobar" + std::string(100000, '.') + "foobar\n"}});
  const auto r = Search(*segment, Everything("fo+bar"));
  ASSERT_TRUE(r.ok());
  const LineMatch& line = r->files.at(0).lines.at(0);
  EXPECT_TRUE(line.truncated);
  EXPECT_EQ(line.ranges, (std::vector<ByteRange>{{kMaxLineBytes - 2, kMaxLineBytes}}));
}

// Text where almost every line looks promising and does not match, so that the
// matcher gives up on its first strategy and lets RE2 do all of the work.
TEST(Searcher, SwitchesToThePlainRegexAfterManyMisses) {
  TempDir dir;
  std::mt19937 rng(3);
  std::vector<Doc> docs;
  for (int i = 0; i < 8; ++i) {
    std::string text;
    while (text.size() < 25000) {
      text += rng() % 50 == 0 ? "x12-ab;" : rng() % 2 ? "12-ab" : "AB_12 :=";
      text += rng() % 7 == 0 ? "\n" : rng() % 3 == 0 ? "\n\n" : " ";
    }
    docs.push_back({"r", std::to_string(i), text});
  }
  auto segment = BuildAndOpen(dir, docs);
  for (const char* p : {"[0-9]{2}-[a-z]{2}[0-9;]$", "\\b[a-z][0-9]+-[a-z]+;", "[A-Z]_[0-9]+ :?=$", ":=.*;", "(;|:)$",
                        "^[0-9]+-[a-z]+$", "(?-m)^[0-9]+-[a-z]+$", "[A-Z]{2}_[0-9]{2}", "(ab;|_12).*x"}) {
    ExpectSameAsFullScan(*segment, docs, Everything(p));
    SearchOptions o = Everything(p);
    o.ignore_case = true;
    ExpectSameAsFullScan(*segment, docs, o);
  }
}

// A posting list with correct checksums but wrong contents, as a buggy builder
// might write. The list of "abc" is a single byte: the gap before its only id.
TEST(Searcher, IgnoresIdsOfChunksThatDoNotExist) {
  TempDir dir;
  testing::Build(dir.file("a.seg"), {{"r", "p", "abc\n"}});
  const std::string good = testing::ReadFile(dir.file("a.seg"));
  for (const char id : {'\x01', '\x03', '\x7F'}) {
    std::string bytes = good;
    SegmentHeader header;
    std::memcpy(&header, bytes.data(), sizeof(header));
    SectionEntry& postings = header.sections[kPostings];
    ASSERT_EQ(postings.length, 1u);
    bytes[postings.offset] = id;
    const auto checksum = [&](uint64_t offset, uint64_t length) {
      return static_cast<uint32_t>(absl::ComputeCrc32c(std::string_view(bytes).substr(offset, length)));
    };
    postings.crc = checksum(postings.offset, PadTo8(postings.length));
    std::memcpy(bytes.data(), &header, sizeof(header));
    header.header_crc = checksum(0, offsetof(SegmentHeader, header_crc));
    std::memcpy(bytes.data(), &header, sizeof(header));
    testing::WriteFile(dir.file("bad.seg"), bytes);

    auto segment = Segment::Open(dir.file("bad.seg"));
    ASSERT_TRUE(segment.ok()) << segment.status();
    EXPECT_TRUE(Evaluate(TrigramQuery::ForString("abc"), **segment).chunks.empty()) << "id " << int{id};
  }
}

// Builds random patterns from a small alphabet, so that matches, near misses
// and shared trigrams are all common.
class PatternGenerator {
 public:
  explicit PatternGenerator(uint32_t seed) : rng_(seed) {}

  std::string Pattern() {
    std::string p = Alternation(0);
    if (Chance(20)) p = "^" + p;
    if (Chance(20)) p += "$";
    if (Chance(12)) p = "(?i)" + p;
    return p;
  }

  std::string Text() {
    static const std::vector<std::string> kWords = {"abc", "abd",  "ABC",      "bcd",      "foo",
                                                    "Foo", "k",    "K",        "s",        "S",
                                                    " ",   " ",    "_",        "a",        "b",
                                                    "c",   "x1",   "{2}",      ".",        "\\",
                                                    "-",   "]",    "\xC3\xA9", "\xC3\x89", "\xE2\x84\xAA",
                                                    "12",  "2026", "\xC5\xBF", "\xFF",     "\t"};
    std::string s;
    for (size_t lines = rng_() % 8; lines > 0; --lines) {
      for (size_t words = rng_() % 7; words > 0; --words) s += kWords[rng_() % kWords.size()];
      if (lines > 1 || Chance(70)) s += '\n';
    }
    return s;
  }

  bool Chance(uint32_t percent) { return rng_() % 100 < percent; }

 private:
  std::string Pick(std::initializer_list<const char*> choices) { return *(choices.begin() + rng_() % choices.size()); }

  std::string Alternation(int depth) {
    std::string p = Sequence(depth);
    while (Chance(18)) p += "|" + Sequence(depth);
    return p;
  }

  std::string Sequence(int depth) {
    std::string p;
    for (uint32_t n = 1 + rng_() % 4; n > 0; --n) p += Repeated(depth);
    return p;
  }

  std::string Repeated(int depth) {
    std::string p = Atom(depth);
    if (Chance(25)) p += Pick({"*", "+", "?", "{2}", "{0,2}", "{1,3}", "{2,}", "{0}", "{4}", "*?", "+?", "??"});
    return p;
  }

  std::string Atom(int depth) {
    if (depth < 3 && Chance(18)) {
      const std::string open =
          Chance(15) ? "(?P<n" + std::to_string(name_++) + ">" : Pick({"(", "(?:", "(?i:", "(?-i:"});
      return open + Alternation(depth + 1) + ")";
    }
    if (Chance(55)) return Pick({"abc", "abd", "bcd", "foo", "Foo", "a", "b", "c", "k", "s", "ab", "bc", "ABC", "x1"});
    return Pick({".",           "\\w",
                 "\\d",         "\\s",
                 "\\S",         "\\b",
                 "\\B",         "[abc]",
                 "[^abc]",      "[a-c]",
                 "[A-Ck]",      "[[:alpha:]]",
                 "[]a]",        "[a\\]-]",
                 "[\\w-]",      "\\x61",
                 "\\x{62}",     "\\143",
                 "\\t",         "\\n",
                 "\\.",         "\\\\",
                 "\\Qa.b\\E",   "\\Q{2}\\E",
                 "[0-9]{2}",    "[A-Z]{3}",
                 "[a-c]{2,}",   "[a-z_]+",
                 "[^\\n ]{4}",  "[[:^alpha:]]",
                 "[^\\d\\W]",   "[^\\pL]",
                 "[a-cx-z]\\W", "{2",
                 "\\{2}",       "\xC3\xA9",
                 "[\xC3\xA9x]", "\xE2\x84\xAA",
                 "\\pL",        "\\PL",
                 "\\p{Lu}",     "\\A",
                 "\\z",         "^",
                 "$",           "\\C",
                 "(?i)",        "(?-i)",
                 "(?s)",        "(?-m)",
                 "(?s:.)",      "_",
                 " ",           "-",
                 "()",          "(\\b$)",
                 "(^\\b)",      "($\\b)",
                 "(\\b^)"});
  }

  std::mt19937 rng_;
  int name_ = 0;  // group names must be unique within a pattern
};

TEST(Equivalence, RandomRegexesMatchFullScan) {
  int valid = 0;
  int matched = 0;
  for (uint32_t corpus = 0; corpus < 60; ++corpus) {
    TempDir dir;
    PatternGenerator random(corpus);
    std::vector<Doc> docs;
    for (int i = 0; i < 40; ++i) docs.push_back({"r", std::to_string(i), random.Text()});
    auto segment = BuildAndOpen(dir, docs);
    ASSERT_NE(segment, nullptr);
    for (int i = 0; i < 500; ++i) {
      SearchOptions o = Everything(random.Pattern());
      o.ignore_case = random.Chance(25);
      o.literal = random.Chance(5);
      if (!o.literal) {
        RE2::Options options(RE2::Quiet);
        options.set_case_sensitive(!o.ignore_case);
        const RE2 re(o.pattern, options);
        if (!re.ok() || static_cast<size_t>(re.ProgramSize()) > kMaxProgramSize) continue;
      }
      ++valid;
      matched += !FullScan(docs, o).empty();
      ExpectSameAsFullScan(*segment, docs, o);
      if (HasFatalFailure()) return;
    }
  }
  // Guards against a generator that quietly stopped testing anything.
  EXPECT_GT(valid, 20000);
  EXPECT_GT(matched, valid / 3);
}

}  // namespace
}  // namespace trawl
