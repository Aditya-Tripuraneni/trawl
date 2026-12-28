#include "core/planner.h"

#include <algorithm>
#include <cstdint>
#include <iterator>
#include <limits>
#include <optional>
#include <set>
#include <utility>

#include "core/trigram.h"

namespace trawl {
namespace {

using StringSet = std::set<std::string>;

constexpr size_t kMaxExact = 64;     // strings tracked exactly
constexpr size_t kMaxEdges = 64;     // prefixes or suffixes tracked
constexpr size_t kMaxClass = 26;     // characters in a class before it means "any"
constexpr size_t kMaxLiterals = 32;  // strings to look for at once
constexpr int kMaxCopies = 3;        // copies of x analysed in x{n}
constexpr int kMaxDepth = 200;       // nested groups before giving up
constexpr uint32_t kMaxRune = 0x10FFFF;

bool IsAsciiLetter(uint32_t c) { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'); }

void AppendUtf8(uint32_t c, std::string* out) {
  const auto put = [&](uint32_t byte) { out->push_back(static_cast<char>(byte)); };
  if (c < 0x80) {
    put(c);
  } else if (c < 0x800) {
    put(0xC0 | (c >> 6));
    put(0x80 | (c & 0x3F));
  } else if (c < 0x10000) {
    put(0xE0 | (c >> 12));
    put(0x80 | ((c >> 6) & 0x3F));
    put(0x80 | (c & 0x3F));
  } else {
    put(0xF0 | (c >> 18));
    put(0x80 | ((c >> 12) & 0x3F));
    put(0x80 | ((c >> 6) & 0x3F));
    put(0x80 | (c & 0x3F));
  }
}

StringSet Cross(const StringSet& a, const StringSet& b) {
  StringSet out;
  for (const std::string& x : a) {
    for (const std::string& y : b) out.insert(x + y);
  }
  return out;
}

TrigramQuery AnyOf(const StringSet& strings) {
  TrigramQuery q = TrigramQuery::None();
  for (const std::string& s : strings) q = TrigramQuery::Or(std::move(q), TrigramQuery::ForString(s));
  return q;
}

// What is known about the strings one part of the pattern can match.
//
// Either `exact` holds all of them, or each of them starts with something in
// `prefixes`, ends with something in `suffixes`, and satisfies `query`. An
// empty string in either set means nothing is known about that end.
struct Strings {
  std::optional<StringSet> exact;
  StringSet prefixes;
  StringSet suffixes;
  TrigramQuery query;

  static Strings Exactly(StringSet s) { return {.exact = std::move(s), .prefixes = {}, .suffixes = {}, .query = {}}; }
  static Strings Unknown() { return {.exact = {}, .prefixes = {""}, .suffixes = {""}, .query = {}}; }

  // Trades the exact set for prefixes and suffixes.
  void Open() {
    if (!exact) return;
    query = TrigramQuery::And(std::move(query), AnyOf(*exact));
    prefixes = suffixes = *std::exchange(exact, std::nullopt);
  }

  // Bounds the sets, first moving what they imply into the query.
  void Shrink() {
    if (exact) {
      const auto shortest = std::min_element(exact->begin(), exact->end(),
                                             [](const auto& a, const auto& b) { return a.size() < b.size(); });
      const bool long_enough = shortest != exact->end() && shortest->size() > 3;
      if (exact->size() <= kMaxExact && !long_enough) return;
      Open();
    }
    ShrinkEdges(&prefixes, [](const std::string& s, size_t n) { return s.substr(0, n); });
    ShrinkEdges(&suffixes, [](const std::string& s, size_t n) { return s.substr(s.size() - std::min(n, s.size())); });
  }

 private:
  template <typename Cut>
  void ShrinkEdges(StringSet* edges, Cut cut) {
    query = TrigramQuery::And(std::move(query), AnyOf(*edges));
    // Two bytes are enough to complete a trigram with whatever comes next.
    for (size_t keep = 2;; --keep) {
      StringSet shorter;
      for (const std::string& s : *edges) shorter.insert(cut(s, keep));
      *edges = std::move(shorter);
      if (edges->size() <= kMaxEdges || keep == 0) break;
    }
    if (edges->contains("")) *edges = {""};
  }
};

Strings Concat(Strings a, Strings b) {
  Strings out;
  if (a.exact && b.exact) {
    out.exact = Cross(*a.exact, *b.exact);
    out.query = TrigramQuery::And(std::move(a.query), std::move(b.query));
    out.Shrink();
    return out;
  }
  const bool a_exact = a.exact.has_value();
  const bool b_exact = b.exact.has_value();
  a.Open();
  b.Open();
  const StringSet joint = Cross(a.suffixes, b.prefixes);
  out.query = TrigramQuery::And(TrigramQuery::And(std::move(a.query), std::move(b.query)), AnyOf(joint));
  out.prefixes = a_exact ? Cross(a.prefixes, b.prefixes) : std::move(a.prefixes);
  out.suffixes = b_exact ? Cross(a.suffixes, b.suffixes) : std::move(b.suffixes);
  out.Shrink();
  return out;
}

Strings Alternate(Strings a, Strings b) {
  if (a.exact && b.exact) {
    a.exact->merge(*b.exact);
    // Both queries hold for their own strings, so only their OR holds here.
    a.query = TrigramQuery::Or(std::move(a.query), std::move(b.query));
  } else {
    a.Open();
    b.Open();
    a.prefixes.merge(b.prefixes);
    a.suffixes.merge(b.suffixes);
    a.query = TrigramQuery::Or(std::move(a.query), std::move(b.query));
  }
  a.Shrink();
  return a;
}

// Requires both of two edges. False if this code cannot express that.
bool Combine(Edge a, Edge* b) {
  if (*b == Edge::kNone || a == *b) {
    *b = a;
    return true;
  }
  return a == Edge::kNone;
}

// A run of literal characters.
struct Run {
  std::string text;
  Edge before = Edge::kNone;
  Edge after = Edge::kNone;
  bool folded = false;  // holds a letter that matches either case
  bool cased = false;   // holds a letter that matches one case
  bool pure = true;     // nothing is required beyond the text and its edges

  static Run ZeroWidth(Edge before, Edge after, bool pure) {
    return {.text = "", .before = before, .after = after, .folded = false, .cased = false, .pure = pure};
  }

  void Append(const Run& next) {
    pure &= next.pure;
    if (text.empty()) {
      // Whatever held at this empty run holds where the next one starts.
      const Edge start = before;
      const Edge end = after;
      *this = {.text = next.text,
               .before = next.before,
               .after = next.after,
               .folded = next.folded,
               .cased = next.cased,
               .pure = pure};
      pure &= Combine(start, &before);
      if (next.text.empty()) {
        pure &= Combine(end, &after);
      } else {
        pure &= end == Edge::kNone;
      }
      return;
    }
    if (next.text.empty()) {
      // A word boundary is the same seen from either side, but no line starts
      // after some text.
      pure &= next.before != Edge::kLineEdge && Combine(next.before, &after) && Combine(next.after, &after);
      return;
    }
    pure &= after == Edge::kNone && next.before == Edge::kNone;
    text += next.text;
    after = next.after;
    folded |= next.folded;
    cased |= next.cased;
  }

  RequiredLiterals ToLiterals(bool whole) const {
    if (text.empty()) return {};
    RequiredLiterals out{.any_of = {text},
                         .ignore_case = folded,
                         .is_whole = whole && pure && !(folded && cased),
                         .before = Edge::kNone,
                         .after = Edge::kNone};
    if (out.is_whole) {
      out.before = before;
      out.after = after;
    }
    if (folded) FoldAscii(&out.any_of[0]);
    return out;
  }

  static void FoldAscii(std::string* s) {
    for (char& c : *s) c = static_cast<char>(trawl::FoldAscii(static_cast<unsigned char>(c)));
  }
};

// Longer strings are rarer, and fewer strings are quicker to look for.
bool IsBetter(const RequiredLiterals& a, const RequiredLiterals& b) {
  if (a.empty() || b.empty()) return !a.empty();
  if (a.ShortestLength() != b.ShortestLength()) return a.ShortestLength() > b.ShortestLength();
  return a.any_of.size() < b.any_of.size();
}

void KeepBetter(RequiredLiterals candidate, RequiredLiterals* best) {
  if (IsBetter(candidate, *best)) *best = std::move(candidate);
}

// What matches of either `a` or `b` contain.
RequiredLiterals Union(RequiredLiterals a, RequiredLiterals b) {
  if (a.empty() || b.empty() || a.any_of.size() + b.any_of.size() > kMaxLiterals) return {};
  a.is_whole = false;
  a.before = a.after = Edge::kNone;
  a.any_of.insert(a.any_of.end(), std::make_move_iterator(b.any_of.begin()), std::make_move_iterator(b.any_of.end()));
  if (a.ignore_case || b.ignore_case) {
    a.ignore_case = true;
    for (std::string& s : a.any_of) Run::FoldAscii(&s);
  }
  // Where "abc" is looked for, looking for "xabcy" as well adds nothing.
  std::sort(a.any_of.begin(), a.any_of.end(),
            [](const auto& x, const auto& y) { return x.size() != y.size() ? x.size() < y.size() : x < y; });
  std::vector<std::string> kept;
  for (std::string& s : a.any_of) {
    const bool covered =
        std::any_of(kept.begin(), kept.end(), [&](const auto& k) { return s.find(k) != std::string::npos; });
    if (!covered) kept.push_back(std::move(s));
  }
  a.any_of = std::move(kept);
  return a;
}

struct Node {
  Strings strings;
  std::optional<Run> run;  // set if this part matches exactly one string
  RequiredLiterals best;   // otherwise, the best that is known

  static Node Unknown() { return {.strings = Strings::Unknown(), .run = {}, .best = {}}; }
  static Node ZeroWidth(Run run) { return {.strings = Strings::Exactly({""}), .run = std::move(run), .best = {}}; }
  static Node Empty() { return ZeroWidth(Run::ZeroWidth(Edge::kNone, Edge::kNone, true)); }

  RequiredLiterals Best() const { return run ? run->ToLiterals(/*whole=*/false) : best; }
};

// Joins parts in sequence, stitching neighbouring literals together.
class Sequence {
 public:
  void Append(Node node) {
    strings_ = Concat(std::move(strings_), std::move(node.strings));
    if (node.run) {
      run_.Append(*node.run);
      return;
    }
    KeepBetter(run_.ToLiterals(false), &best_);
    KeepBetter(std::move(node.best), &best_);
    run_ = {};
    single_run_ = false;
  }

  Node Finish() && {
    if (single_run_) return {.strings = std::move(strings_), .run = std::move(run_), .best = {}};
    KeepBetter(run_.ToLiterals(false), &best_);
    return {.strings = std::move(strings_), .run = {}, .best = std::move(best_)};
  }

 private:
  Strings strings_ = Strings::Exactly({""});
  Run run_;
  bool single_run_ = true;
  RequiredLiterals best_;
};

Node Repeat(Node node, int min, bool unbounded_or_more) {
  if (min == 0) {
    if (!unbounded_or_more) return Node::Empty();  // x{0}
    return Node::Unknown();
  }
  Strings strings = node.strings;
  // Copies bring nothing new to the query except where they touch.
  Strings copy = node.strings;
  copy.query = TrigramQuery::All();
  for (int i = 1; i < std::min(min, kMaxCopies); ++i) strings = Concat(std::move(strings), copy);
  if (unbounded_or_more || min > kMaxCopies) {
    // Longer matches start and end with these strings and contain them.
    strings.Open();
    strings.Shrink();
  }
  if (min == 1 && !unbounded_or_more) return node;
  return {.strings = std::move(strings), .run = {}, .best = node.Best()};
}

// Follows RE2's syntax. The pattern is known to be valid, so this only has to
// be right about valid patterns; whatever it does not know sets `failed_`.
class Parser {
 public:
  Parser(std::string_view pattern, bool ignore_case) : rest_(pattern), ignore_case_(ignore_case) {}

  std::optional<Node> Parse() {
    Node node = ParseAlternation(ignore_case_, 0);
    if (failed_ || !rest_.empty()) return std::nullopt;
    return node;
  }

  Node ParseLiteral() {
    Sequence sequence;
    while (!rest_.empty() && !failed_) sequence.Append(Character(NextRune(), ignore_case_));
    return std::move(sequence).Finish();
  }

  bool failed() const { return failed_; }
  bool folds_case() const { return folds_case_; }
  bool line_by_line() const { return line_by_line_; }

 private:
  bool Eat(std::string_view token) {
    if (!rest_.starts_with(token)) return false;
    rest_.remove_prefix(token.size());
    return true;
  }

  Node Fail() {
    failed_ = true;
    rest_ = {};
    return Node::Unknown();
  }

  uint32_t NextRune() {
    if (rest_.empty()) {
      failed_ = true;
      return 0;
    }
    const auto lead = static_cast<unsigned char>(rest_.front());
    const size_t length = lead < 0x80 ? 1 : lead < 0xC0 ? 0 : lead < 0xE0 ? 2 : lead < 0xF0 ? 3 : 4;
    if (length == 0 || rest_.size() < length) {
      failed_ = true;
      rest_ = {};
      return 0;
    }
    uint32_t rune = length == 1 ? lead : lead & (0x7Fu >> length);
    for (size_t i = 1; i < length; ++i) rune = (rune << 6) | (static_cast<unsigned char>(rest_[i]) & 0x3Fu);
    rest_.remove_prefix(length);
    return rune;
  }

  Node Character(uint32_t c, bool ignore_case) {
    if (ignore_case) folds_case_ = true;
    // A newline never matches; saying "unknown" is safe and simpler. Other
    // letters have case variants this code does not know.
    if (c == '\n' || (ignore_case && c >= 0x80)) return Node::Unknown();
    Run run;
    AppendUtf8(c, &run.text);
    run.folded = ignore_case && IsAsciiLetter(c);
    run.cased = !ignore_case && IsAsciiLetter(c);
    std::string folded = run.text;
    if (c < 0x80) folded[0] = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
    return {.strings = Strings::Exactly({std::move(folded)}), .run = std::move(run), .best = {}};
  }

  Node ParseAlternation(bool ignore_case, int depth) {
    if (depth > kMaxDepth) return Fail();
    // "(?i)" holds to the end of the group, across "|".
    Node first = ParseSequence(&ignore_case, depth);
    if (!rest_.starts_with('|')) return first;
    Strings strings = std::move(first.strings);
    RequiredLiterals best = first.Best();
    while (!failed_ && Eat("|")) {
      Node next = ParseSequence(&ignore_case, depth);
      best = Union(std::move(best), next.Best());
      strings = Alternate(std::move(strings), std::move(next.strings));
    }
    return {.strings = std::move(strings), .run = {}, .best = std::move(best)};
  }

  Node ParseSequence(bool* ignore_case, int depth) {
    Sequence sequence;
    std::optional<Node> last;  // held back in case a repetition follows
    const auto push = [&](Node node) {
      if (last) sequence.Append(*std::move(last));
      last = std::move(node);
    };
    while (!failed_ && !rest_.empty() && rest_.front() != '|' && rest_.front() != ')') {
      if (Eat("\\Q")) {
        while (!failed_ && !rest_.empty() && !Eat("\\E")) push(Character(NextRune(), *ignore_case));
        continue;
      }
      if (Eat("\\E")) continue;
      int min = 0;
      bool more = false;
      if (EatRepetition(&min, &more)) {
        if (!last) return Fail();
        if (min == 0 && more && max_is_one_) {
          Node optional = Node::Unknown();
          optional.strings = Alternate(std::move(last->strings), Strings::Exactly({""}));
          last = std::move(optional);
        } else {
          last = Repeat(*std::move(last), min, more);
        }
        continue;
      }
      if (rest_.starts_with("(?") && !rest_.starts_with("(?P<") && !rest_.starts_with("(?<")) {
        rest_.remove_prefix(2);
        bool group_case = *ignore_case;
        if (!EatFlags(&group_case)) return Fail();
        if (Eat(")")) {
          *ignore_case = group_case;
          continue;
        }
        if (!Eat(":")) return Fail();
        push(ParseGroupBody(group_case, depth));
        continue;
      }
      if (Eat("(")) {
        if (Eat("?P<") || Eat("?<")) {
          const size_t close = rest_.find('>');
          if (close == std::string_view::npos) return Fail();
          rest_.remove_prefix(close + 1);
        }
        push(ParseGroupBody(*ignore_case, depth));
        continue;
      }
      push(ParseAtom(*ignore_case));
    }
    if (last) sequence.Append(*std::move(last));
    return std::move(sequence).Finish();
  }

  Node ParseGroupBody(bool ignore_case, int depth) {
    Node node = ParseAlternation(ignore_case, depth + 1);
    if (!Eat(")")) return Fail();
    return node;
  }

  // The flags of "(?flags)" or "(?flags:", leaving the ")" or ":".
  bool EatFlags(bool* ignore_case) {
    bool on = true;
    while (!rest_.empty()) {
      switch (rest_.front()) {
        case 'i':
          *ignore_case = on;
          break;
        case 'm':
          // Without "m", "^" and "$" mean the edges of the text.
          if (!on) line_by_line_ = true;
          break;
        case 's':
        case 'U':
          break;
        case '-':
          on = false;
          break;
        default:
          return true;
      }
      rest_.remove_prefix(1);
    }
    return false;
  }

  std::optional<int> EatNumber() {
    int n = 0;
    size_t digits = 0;
    while (digits < rest_.size() && rest_[digits] >= '0' && rest_[digits] <= '9') {
      n = std::min(n * 10 + (rest_[digits] - '0'), 1000);  // more is an error
      ++digits;
    }
    // RE2 takes "x{02}" and "x{9876543210}" for plain text.
    if (digits == 0 || digits > 9 || (digits > 1 && rest_[0] == '0')) return std::nullopt;
    rest_.remove_prefix(digits);
    return n;
  }

  // Reads "*", "+", "?" or "{n,m}" and a lazy marker. `more` is set if more
  // than `min` copies are allowed.
  bool EatRepetition(int* min, bool* more) {
    max_is_one_ = false;
    const std::string_view start = rest_;
    if (Eat("*")) {
      *min = 0;
      *more = true;
    } else if (Eat("+")) {
      *min = 1;
      *more = true;
    } else if (Eat("?")) {
      *min = 0;
      *more = true;
      max_is_one_ = true;
    } else if (Eat("{")) {
      const auto lower = EatNumber();
      std::optional<int> upper = lower;
      bool bounded = true;
      if (lower && Eat(",")) {
        upper = EatNumber();
        bounded = upper.has_value();
      }
      if (!lower || !Eat("}")) {  // not a repetition, so "{" is an ordinary character
        rest_ = start;
        return false;
      }
      *min = *lower;
      *more = !bounded || *upper > *lower;
      max_is_one_ = bounded && *upper == 1;
    } else {
      return false;
    }
    Eat("?");
    return true;
  }

  Node ParseAtom(bool ignore_case) {
    if (Eat(".")) return Node::Unknown();
    if (Eat("^")) return Node::ZeroWidth(Run::ZeroWidth(Edge::kLineEdge, Edge::kNone, true));
    if (Eat("$")) return Node::ZeroWidth(Run::ZeroWidth(Edge::kNone, Edge::kLineEdge, true));
    if (Eat("[")) return ParseClass(ignore_case);
    if (!rest_.starts_with('\\')) return Character(NextRune(), ignore_case);
    if (Eat("\\b")) return Node::ZeroWidth(Run::ZeroWidth(Edge::kWordBoundary, Edge::kNone, true));
    if (Eat("\\B")) return Node::ZeroWidth(Run::ZeroWidth(Edge::kNone, Edge::kNone, false));
    if (Eat("\\A") || Eat("\\z")) {
      line_by_line_ = true;
      return Node::ZeroWidth(Run::ZeroWidth(Edge::kNone, Edge::kNone, false));
    }
    if (Eat("\\C")) {  // any byte, even a newline
      line_by_line_ = true;
      return Node::Unknown();
    }
    if (EatNamedClass()) return Node::Unknown();
    const auto c = ParseEscape();
    return c ? Character(*c, ignore_case) : Fail();
  }

  // \d, \pL, \p{Greek} and so on.
  bool EatNamedClass() {
    if (rest_.size() < 2 || rest_[0] != '\\') return false;
    switch (rest_[1]) {
      case 'd':
      case 'D':
      case 's':
      case 'S':
      case 'w':
      case 'W':
        rest_.remove_prefix(2);
        return true;
      case 'p':
      case 'P':
        rest_.remove_prefix(2);
        if (rest_.starts_with('{')) {
          const size_t close = rest_.find('}');
          if (close == std::string_view::npos) {
            failed_ = true;
          } else {
            rest_.remove_prefix(close + 1);
          }
        } else {
          NextRune();
        }
        return true;
      default:
        return false;
    }
  }

  static int HexDigit(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
  }

  // An escape that stands for one character.
  std::optional<uint32_t> ParseEscape() {
    if (!Eat("\\") || rest_.empty()) return std::nullopt;
    const char c = rest_.front();
    if (c >= '0' && c <= '7') {
      uint32_t code = 0;
      for (int i = 0; i < 3 && !rest_.empty() && rest_.front() >= '0' && rest_.front() <= '7'; ++i) {
        code = code * 8 + static_cast<uint32_t>(rest_.front() - '0');
        rest_.remove_prefix(1);
      }
      return code;
    }
    if (Eat("x")) return ParseHex();
    static constexpr std::pair<std::string_view, uint32_t> kNamed[] = {
        {"a", '\a'}, {"f", '\f'}, {"t", '\t'}, {"n", '\n'}, {"r", '\r'}, {"v", '\v'},
    };
    for (const auto& [name, value] : kNamed) {
      if (Eat(name)) return value;
    }
    const bool is_word = IsAsciiLetter(static_cast<unsigned char>(c)) || (c >= '0' && c <= '9');
    if (is_word || static_cast<unsigned char>(c) >= 0x80) return std::nullopt;
    rest_.remove_prefix(1);
    return static_cast<unsigned char>(c);
  }

  std::optional<uint32_t> ParseHex() {
    const bool braced = Eat("{");
    uint32_t code = 0;
    int digits = 0;
    while (!rest_.empty() && HexDigit(rest_.front()) >= 0 && (braced || digits < 2)) {
      code = code * 16 + static_cast<uint32_t>(HexDigit(rest_.front()));
      if (code > kMaxRune) return std::nullopt;
      rest_.remove_prefix(1);
      ++digits;
    }
    if (digits == 0 || (braced && !Eat("}"))) return std::nullopt;
    return code;
  }

  Node ParseClass(bool ignore_case) {
    if (ignore_case) folds_case_ = true;
    const bool negated = Eat("^");
    bool too_many = negated;
    StringSet members;
    for (bool first = true; first || !rest_.starts_with(']'); first = false) {
      if (failed_ || rest_.empty()) return Fail();
      if (rest_.starts_with("[:")) {
        if (const size_t close = rest_.find(":]", 2); close != std::string_view::npos) {
          rest_.remove_prefix(close + 2);
          too_many = true;
          continue;
        }
      }
      if (EatNamedClass()) {
        too_many = true;
        continue;
      }
      const auto low = ParseClassCharacter();
      auto high = low;
      if (rest_.size() >= 2 && rest_[0] == '-' && rest_[1] != ']') {
        rest_.remove_prefix(1);
        high = ParseClassCharacter();
      }
      if (!low || !high || *high < *low) return Fail();
      if (*high - *low >= 2 * kMaxClass) {
        too_many = true;
        continue;
      }
      for (uint32_t c = *low; c <= *high; ++c) {
        if (c == '\n' || (ignore_case && c >= 0x80)) {
          too_many = true;
          break;
        }
        std::string s;
        AppendUtf8(c, &s);
        if (c < 0x80) s[0] = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
        members.insert(std::move(s));
      }
    }
    rest_.remove_prefix(1);
    if (too_many || members.size() > kMaxClass) return Node::Unknown();
    return {.strings = Strings::Exactly(std::move(members)), .run = {}, .best = {}};
  }

  std::optional<uint32_t> ParseClassCharacter() {
    if (rest_.starts_with('\\')) return ParseEscape();
    const uint32_t c = NextRune();
    if (failed_) return std::nullopt;
    return c;
  }

  std::string_view rest_;
  bool ignore_case_;
  bool failed_ = false;
  bool folds_case_ = false;
  bool line_by_line_ = false;
  bool max_is_one_ = false;
};

}  // namespace

size_t RequiredLiterals::ShortestLength() const {
  size_t shortest = std::numeric_limits<size_t>::max();
  for (const std::string& s : any_of) shortest = std::min(shortest, s.size());
  return any_of.empty() ? 0 : shortest;
}

Plan MakePlan(std::string_view pattern, const PlanOptions& options) {
  Parser parser(pattern, options.ignore_case);
  std::optional<Node> node;
  if (options.literal) {
    node = parser.ParseLiteral();
    if (parser.failed()) node.reset();
  } else {
    node = parser.Parse();
  }
  if (!node) return {.query = TrigramQuery::All(), .literals = {}, .folds_case = true, .line_by_line = true};

  RequiredLiterals literals = node->run ? node->run->ToLiterals(/*whole=*/true) : std::move(node->best);
  node->strings.Open();
  node->strings.Shrink();
  return {
      .query = std::move(node->strings.query),
      .literals = std::move(literals),
      .folds_case = parser.folds_case(),
      .line_by_line = parser.line_by_line(),
  };
}

}  // namespace trawl
