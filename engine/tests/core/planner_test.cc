#include "core/planner.h"

#include <chrono>
#include <string>

#include "gtest/gtest.h"

namespace trawl {
namespace {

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

TEST(Planner, LineByLineWhenTextEdgesMatter) {
  EXPECT_FALSE(MakePlan("^abc$", {}).line_by_line);
  EXPECT_TRUE(MakePlan("\\Aabc", {}).line_by_line);
  EXPECT_TRUE(MakePlan("abc\\z", {}).line_by_line);
  EXPECT_TRUE(MakePlan("(?-m)^abc", {}).line_by_line);
  EXPECT_TRUE(MakePlan("a\\Cb", {}).line_by_line);
  EXPECT_FALSE(MakePlan("\\Aabc", {.literal = true}).line_by_line);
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
  std::string classes;
  for (int i = 0; i < 500; ++i) classes += "[abc][def]";
  for (const std::string& pattern :
       {std::string("(a|b|c){0,20}"), std::string("(abc|bcd|cde){20}"), nested, repeats, alternatives, classes}) {
    const auto start = std::chrono::steady_clock::now();
    const Plan plan = MakePlan(pattern, {});
    const std::chrono::duration<double, std::milli> took = std::chrono::steady_clock::now() - start;
    EXPECT_LT(took.count(), 50) << pattern.substr(0, 40);
    EXPECT_LT(plan.query.Size(), 5000u) << pattern.substr(0, 40);
  }
}

}  // namespace
}  // namespace trawl
