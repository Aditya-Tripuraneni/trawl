#include "core/planner.h"

#include <chrono>
#include <string>

#include "gtest/gtest.h"

namespace trawl {
namespace {

using namespace std::string_literals;

std::string Query(std::string_view pattern, PlanOptions options = {}) {
  return MakePlan(pattern, options).query.ToString();
}

TEST(Planner, Literals) {
  EXPECT_EQ(Query("hello"), "ell hel llo");
  EXPECT_EQ(Query("Hello"), "ell hel llo") << "the index is case-folded";
  EXPECT_EQ(Query("abc"), "abc");
  EXPECT_EQ(Query("ab"), "ALL");
  EXPECT_EQ(Query(""), "ALL");
  EXPECT_EQ(Query("a.c[", {.literal = true}), ".c[ a.c");
}

TEST(Planner, Operators) {
  EXPECT_EQ(Query("abc|def"), "(abc|def)");
  EXPECT_EQ(Query("abc|de"), "ALL");
  EXPECT_EQ(Query("(abc)?def"), "def");
  EXPECT_EQ(Query("(abc)*def"), "def");
  EXPECT_EQ(Query("(abc)+def"), "abc bcd cde def");
  EXPECT_EQ(Query("abc.*def"), "abc def");
  EXPECT_EQ(Query("ab[cd]"), "(abc|abd)");
  EXPECT_EQ(Query("ab[^c]de"), "ALL");
  EXPECT_EQ(Query("a(bc|de)f"), "((abc bcf)|(ade def))");
  EXPECT_EQ(Query("ab{3}"), "abb bbb");
  EXPECT_EQ(Query("(?:abc){2}"), "abc bca cab");
  EXPECT_EQ(Query("x{0}abc"), "abc");
  EXPECT_EQ(Query("^abc$"), "abc");
  EXPECT_EQ(Query("\\babc\\b"), "abc");
  EXPECT_EQ(Query(".*"), "ALL");
}

TEST(Planner, Syntax) {
  EXPECT_EQ(Query("\\Qa.b\\Ec"), ".bc a.b");
  EXPECT_EQ(Query("\\Qa.b"), "a.b");
  EXPECT_EQ(Query("a\\.b"), "a.b");
  EXPECT_EQ(Query("\\x61\\x{62}\\143"), "abc");
  EXPECT_EQ(Query("ab{c}"), "ab{ b{c {c}");
  EXPECT_EQ(Query("(?P<name>abc)"), "abc");
  EXPECT_EQ(Query("(?<name>abc)"), "abc");
  EXPECT_EQ(Query("a[]]b"), "a]b");
  EXPECT_EQ(Query("a[b\\]]c"), "(a]c|abc)");
  EXPECT_EQ(Query("ab[[:alpha:]]cd"), "ALL");
  EXPECT_EQ(Query("abc\\pLdef"), "abc def");
  EXPECT_EQ(Query("abc\\p{Greek}def"), "abc def");
  EXPECT_EQ(Query("abc\\w+?def"), "abc def");
  EXPECT_EQ(Query("abc\\n"), "abc");
}

TEST(Planner, CaseFolding) {
  EXPECT_EQ(Query("ABC", {.ignore_case = true}), "abc");
  EXPECT_FALSE(MakePlan("abc", {}).folds_case);
  EXPECT_TRUE(MakePlan("abc", {.ignore_case = true}).folds_case);
  EXPECT_TRUE(MakePlan("x(?i)abc", {}).folds_case);
  EXPECT_TRUE(MakePlan("(?i:a)bc", {}).folds_case);
  EXPECT_EQ(Query("ab\xC3\xA9"), "ab\\xc3 b\\xc3\\xa9");
  EXPECT_EQ(Query("ab\xC3\xA9", {.ignore_case = true}), "ALL") << "also matches the capital letter";
  EXPECT_EQ(Query("ab\xC3\xA9", {.literal = true, .ignore_case = true}), "ALL");
}

TEST(Planner, RequiredLiteral) {
  const auto literal = [](std::string_view p, PlanOptions o = {}) {
    const RequiredLiterals l = MakePlan(p, o).literals;
    std::string out;
    for (const std::string& s : l.any_of) out += (out.empty() ? "" : "|") + s;
    static constexpr const char* kEdges[] = {"", "b", "l"};
    if (l.before != Edge::kNone) out = std::string(kEdges[static_cast<int>(l.before)]) + "<" + out;
    if (l.after != Edge::kNone) out += std::string(">") + kEdges[static_cast<int>(l.after)];
    return out + (l.ignore_case ? "/i" : "") + (l.is_whole ? "/whole" : "");
  };
  EXPECT_EQ(literal("Hello"), "Hello/whole");
  EXPECT_EQ(literal("Hello", {.ignore_case = true}), "hello/i/whole");
  EXPECT_EQ(literal("a.b", {.literal = true}), "a.b/whole");
  EXPECT_EQ(literal("(Hel)(lo)"), "Hello/whole");
  EXPECT_EQ(literal("foo.*barbaz"), "barbaz");
  EXPECT_EQ(literal("\\bfoo\\b"), "b<foo>b/whole");
  EXPECT_EQ(literal("^foo"), "l<foo/whole");
  EXPECT_EQ(literal("(^)(foo)($)"), "l<foo>l/whole");
  EXPECT_EQ(literal("\\bfoo.*"), "foo");
  EXPECT_EQ(literal("fo\\bo"), "foo") << "an edge in the middle cannot be expressed";
  EXPECT_EQ(literal("foo^"), "foo");
  EXPECT_EQ(literal("$foo"), "foo");
  EXPECT_EQ(literal("^\\bfoo"), "foo");
  EXPECT_EQ(literal("foo\\B"), "foo");
  EXPECT_EQ(literal("\\b"), "");
  EXPECT_EQ(literal("foo|bar"), "bar|foo");
  EXPECT_EQ(literal("(kmalloc|kzalloc|vmalloc)\\("), "kmalloc|kzalloc|vmalloc");
  EXPECT_EQ(literal("foo|xfoo|ba.*r"), "ba|foo");
  EXPECT_EQ(literal("foo|[a-z]+"), "");
  EXPECT_EQ(literal("Foo|(?i:bar)"), "bar|foo/i");
  EXPECT_EQ(literal("(abcd|efgh).*xyz"), "abcd|efgh");
  EXPECT_EQ(literal("(foo)?ba"), "ba");
  EXPECT_EQ(literal("(foo)+"), "foo");
  EXPECT_EQ(literal("Foo(?i)Bar"), "foobar/i") << "weaker than the pattern, so not whole";
  EXPECT_EQ(literal("a\\nb"), "a") << "matches nothing, but must not claim otherwise";
}

// Writes a window as one class per byte, such as "[0-9]-". A "!" at the end
// says that whatever fits is a match.
std::string WindowOf(std::string_view pattern, PlanOptions options = {}) {
  const RequiredWindow w = MakePlan(pattern, options).window;
  std::string out;
  for (const ByteSet& set : w.window) {
    std::string members;
    for (unsigned c = 0; c < 0x80; ++c) {
      const auto has = [&](unsigned b) { return b < 0x80 && set.Contains(static_cast<unsigned char>(b)); };
      if (!has(c)) continue;
      const unsigned first = c;
      while (has(c + 1)) ++c;
      members += static_cast<char>(first);
      if (c > first + 1) members += '-';
      if (c > first) members += static_cast<char>(c);
    }
    if (set == ByteSet::Any()) {
      out += '.';
    } else if (set.has_non_ascii()) {
      out += "[" + members + "+]";
    } else {
      out += members.size() == 1 ? members : "[" + members + "]";
    }
  }
  return out + (w.is_match ? "!" : "");
}

TEST(Planner, RequiredWindow) {
  EXPECT_EQ(WindowOf("[A-C]{3}_\\d"), "[A-C][A-C][A-C]_[0-9]!");
  EXPECT_EQ(WindowOf("[A-C]{2,}"), "[A-C][A-C]!");
  EXPECT_EQ(WindowOf("[A-C]+_[0-9]+"), "[A-C]_[0-9]!") << "one of each is enough for a match";
  EXPECT_EQ(WindowOf("x*ab.*"), "ab!");
  EXPECT_EQ(WindowOf("[A-C]+-x+-[0-9]+"), "[A-C]-x") << "the middle can be longer, so finding it is not enough";
  EXPECT_EQ(WindowOf("\\bx[ab]"), "x[ab]") << "a boundary is checked by the regex";
  EXPECT_EQ(WindowOf("x$"), "x");
  EXPECT_EQ(WindowOf("a|b"), "[ab]!");
  EXPECT_EQ(WindowOf("ab|ac"), "a[bc]!");
  EXPECT_EQ(WindowOf("ab|cd"), "[ac][bd]") << "ad would fit too";
  EXPECT_EQ(WindowOf("1ab|b"), "b");
  EXPECT_EQ(WindowOf("(ab)?"), "") << "nothing is required";
  EXPECT_EQ(WindowOf("x{0}y"), "y!");
  EXPECT_EQ(WindowOf("(a?b?){2}c"), "c!");
  EXPECT_EQ(WindowOf("aB", {.ignore_case = true}), "[Aa][Bb]!");
  EXPECT_EQ(WindowOf("a.b", {.literal = true}), "a.b!") << "here the dot is a dot";
}

TEST(Planner, RequiredWindowOfClasses) {
  EXPECT_EQ(WindowOf("[[:upper:]x]"), "[A-Zx]!");
  EXPECT_EQ(WindowOf("(?i)[[:upper:]]"), "[A-Za-z]!");
  EXPECT_EQ(WindowOf("\\w"), "[0-9A-Z_a-z]!");
  EXPECT_EQ(WindowOf("[^\\x00-\\x60\\x63-\\x7f]"), "[ab+]") << "or a character outside ASCII";
  EXPECT_EQ(WindowOf("[^\\W\\d_A-Z]x"), "[a-z+]x");
  EXPECT_EQ(WindowOf("x[^a]"), "x[\0-\t\v-`b-\x7F+]"s);
  EXPECT_EQ(WindowOf("x\\pL"), "x.");
  EXPECT_EQ(WindowOf("x[^\\pL]"), "x.") << "what is not known cannot be negated";
  EXPECT_EQ(WindowOf("(?i)x[\xE2\x84\xAA]"), "[Xx].") << "the Kelvin sign also matches k";
  EXPECT_EQ(WindowOf("\xC3\xA9"), "[+][+]");
  EXPECT_EQ(WindowOf("x.e"), "x.");
}

TEST(Planner, LongWindowsAreCut) {
  EXPECT_EQ(MakePlan("[ab]{64}", {}).window.window.size(), 64u);
  EXPECT_TRUE(MakePlan("[ab]{64}", {}).window.is_match);
  EXPECT_EQ(MakePlan("[ab]{65}", {}).window.window.size(), 64u);
  EXPECT_FALSE(MakePlan("[ab]{65}", {}).window.is_match);
  EXPECT_FALSE(MakePlan("([ab]{9}){9}", {}).window.is_match);
  EXPECT_FALSE(MakePlan("([ab]+c){3}", {}).window.is_match);
}

TEST(Planner, LineByLineWhenTextEdgesMatter) {
  EXPECT_FALSE(MakePlan("^abc$", {}).line_by_line);
  EXPECT_TRUE(MakePlan("\\Aabc", {}).line_by_line);
  EXPECT_TRUE(MakePlan("abc\\z", {}).line_by_line);
  EXPECT_TRUE(MakePlan("(?-m)^abc", {}).line_by_line);
  EXPECT_TRUE(MakePlan("a\\Cb", {}).line_by_line);
  EXPECT_FALSE(MakePlan("\\Aabc", {.literal = true}).line_by_line);
}

TEST(Planner, UnboundedWhenSomethingRepeatsWithoutLimit) {
  for (const char* pattern : {"a*", "xa+?", "a{3,}", "a{0,}", "(a|b*)c", "(?:x(y[a-z]+){2}){0,3}", "[a]*", "\\d+",
                              "\\Qa\\E+", "\\Qab\\E|c*", "(?i)k+", "x{2}(?:y|\\pL{2,})"}) {
    EXPECT_TRUE(MakePlan(pattern, {}).unbounded) << pattern;
  }
  for (const char* pattern : {"abc", "a?", "^.{200}", "a{3}", "a{3,7}?", "(a|b?){9}c", "[*+]", "\\*\\+", "\\Qa*b+\\E",
                              "a{,3}", "a{3,x}", "a{02,}", "[a{3,}]", "\\{3,}", "\\x2a\\x{2b}", "[]*]", "[^]+]",
                              "[[:alpha:]*]"}) {
    EXPECT_FALSE(MakePlan(pattern, {}).unbounded) << pattern;
  }
  EXPECT_FALSE(MakePlan("a*b+", {.literal = true}).unbounded);
  // Too deep for the planner, which then may not claim anything.
  EXPECT_TRUE(MakePlan(std::string(100, '(') + "a" + std::string(100, ')'), {}).unbounded);
}

TEST(Planner, HugePatternsStaySmallAndFast) {
  std::string nested;
  for (int i = 0; i < 1000; ++i) nested += '(';
  nested += "abc";
  for (int i = 0; i < 1000; ++i) nested += ")";
  std::string repeats = "abc";
  for (int i = 0; i < 20; ++i) repeats = "(" + repeats + "){3}";
  std::string alternatives = "abc0";
  for (int i = 1; i < 3000; ++i) alternatives += "|x" + std::to_string(i) + "yz";
  std::string words;
  while (words.size() < 4000) words += "\\w";
  std::string literal(4000, 'x');
  std::string classes;
  for (int i = 0; i < 500; ++i) classes += "[abc][def]";
  for (const std::string& pattern : {std::string("(a|b|c){0,20}"), std::string("(abc|bcd|cde){20}"), nested, repeats,
                                     alternatives, classes, words, literal, "(" + words.substr(0, 1000) + "){1,2}"}) {
    const auto start = std::chrono::steady_clock::now();
    const Plan plan = MakePlan(pattern, {});
    // Milliseconds, really. The limit is this high for slow machines and
    // sanitizers, and still catches anything that grows without bounds.
    EXPECT_LT(std::chrono::steady_clock::now() - start, std::chrono::seconds(5)) << pattern.substr(0, 40);
    EXPECT_LT(plan.query.Size(), 5000u) << pattern.substr(0, 40);
  }
}

}  // namespace
}  // namespace trawl
