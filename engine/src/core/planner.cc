#include "core/planner.h"

#include <algorithm>
#include <cstdint>
#include <optional>
#include <string>
#include <utility>

#include "core/affixes.h"
#include "core/required_literals.h"
#include "core/required_window.h"
#include "core/trigram.h"

namespace trawl {
namespace {

constexpr size_t kMaxClass = 26;  // characters in a class before it means "any"
// Nested groups before giving up. Each takes some 6 KiB of stack, more in a debug
// build, and a thread on macOS has only 512 KiB.
constexpr int kMaxDepth = 32;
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

// What is known about one part of the pattern.
struct Node {
  Affixes affixes;
  LiteralFacts literals;
  WindowFacts window;

  static Node Unknown() {
    return {.affixes = Affixes::Unknown(), .literals = LiteralFacts::Unknown(), .window = WindowFacts::Unknown()};
  }
  // Matches the empty string, but only where `run` allows it.
  static Node Assertion(LiteralRun run) {
    return {.affixes = Affixes::Exactly({""}),
            .literals = LiteralFacts::Exactly(std::move(run)),
            .window = WindowFacts::Assertion()};
  }
  static Node Empty() {
    Node node = Assertion(LiteralRun::ZeroWidth(Edge::kNone, Edge::kNone, true));
    node.window = WindowFacts::Empty();
    return node;
  }
  // One character, of which every byte is in `set`. `exact` says that all
  // ASCII characters in the set match.
  static Node OneOf(const ByteSet& set, bool exact) {
    Node node = Unknown();
    node.window = set.has_non_ascii() ? WindowFacts::Character(set) : WindowFacts::Byte(set, exact);
    return node;
  }
};

Node Alternate(Node a, Node b) {
  return {.affixes = Alternate(std::move(a.affixes), std::move(b.affixes)),
          .literals = Alternate(a.literals, b.literals),
          .window = Alternate(a.window, b.window)};
}

// How often a part may occur.
struct Repetition {
  int min;
  std::optional<int> max;  // none if there is no limit
};

Node Repeat(Node node, const Repetition& times) {
  const bool more = times.max != times.min;
  if (times.min == 0) {
    if (!more) return Node::Empty();  // x{0}
    Node out = Node::Unknown();
    if (times.max == 1) out.affixes = Alternate(std::move(node.affixes), Affixes::Exactly({""}));
    out.window = Alternate(node.window, WindowFacts::Empty());
    return out;
  }
  if (times.min == 1 && !more) return node;
  return {.affixes = Repeat(node.affixes, times.min, more),
          .literals = Repeat(node.literals),
          .window = Repeat(node.window, times.min, more)};
}

// Joins parts in sequence.
class Sequence {
 public:
  void Append(Node node) {
    affixes_ = Concat(std::move(affixes_), std::move(node.affixes));
    literals_.Append(std::move(node.literals));
    window_ = Concat(window_, node.window);
  }

  Node Finish() && {
    return {.affixes = std::move(affixes_), .literals = std::move(literals_).Finish(), .window = std::move(window_)};
  }

 private:
  Affixes affixes_ = Affixes::Exactly({""});
  LiteralSequence literals_;
  WindowFacts window_ = WindowFacts::Empty();
};

// The ASCII members of a POSIX class such as "alpha".
std::optional<ByteSet> PosixClass(std::string_view name) {
  static constexpr std::pair<std::string_view, std::string_view> kClasses[] = {
      // Pairs of first and last characters.
      {"alnum", "09AZaz"},
      {"alpha", "AZaz"},
      {"ascii", {"\0\x7F", 2}},
      {"blank", "\t\t  "},
      {"cntrl", {"\0\x1F\x7F\x7F", 4}},
      {"digit", "09"},
      {"graph", "!~"},
      {"lower", "az"},
      {"print", " ~"},
      {"punct", "!/:@[`{~"},
      {"space", "\t\r  "},
      {"upper", "AZ"},
      {"word", "09AZaz__"},
      {"xdigit", "09AFaf"},
  };
  for (const auto& [known, ranges] : kClasses) {
    if (name != known) continue;
    ByteSet set;
    for (size_t i = 0; i < ranges.size(); i += 2) {
      set.AddRange(static_cast<unsigned char>(ranges[i]), static_cast<unsigned char>(ranges[i + 1]));
    }
    return set;
  }
  return std::nullopt;
}

// Collects what stands between "[" and "]".
class ClassMembers {
 public:
  void AddUnknown() { known_ = few_ = false; }

  void AddSet(const ByteSet& set) {
    set_.Merge(set);
    few_ = false;
  }

  void AddRange(uint32_t low, uint32_t high, bool ignore_case) {
    // What the variants of letters outside ASCII are is not known here; some
    // are ASCII letters.
    if (ignore_case && high >= 0x80) return AddUnknown();
    if (low < 0x80) {
      ByteSet range;
      range.AddRange(static_cast<unsigned char>(low), static_cast<unsigned char>(std::min(high, 0x7Fu)));
      if (ignore_case) range.FoldCase();
      set_.Merge(range);
    }
    if (high >= 0x80) set_.AddNonAscii();
    few_ &= high - low < 2 * kMaxClass;
    for (uint32_t c = low; few_ && c <= high; ++c) {
      std::string s;
      AppendUtf8(c, &s);
      if (c < 0x80) s[0] = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
      strings_.insert(std::move(s));
      few_ = c != '\n' && strings_.size() <= kMaxClass;
    }
  }

  // Whether the class is like "[sS]". RE2 reads that as an "s" that ignores
  // case, and if it merges that with an alternative, as in "[sS]|x", then the
  // variants of "s" and "k" outside ASCII match too.
  bool MayFoldCase(bool negated) const {
    ByteSet set = set_;
    if (negated) set.Invert();
    set.Remove('\n');  // as RE2 does before it looks
    const auto is_both_cases_of = [&](char lower) {
      ByteSet both = ByteSet::Of(static_cast<unsigned char>(lower));
      both.FoldCase();
      if (set.has_non_ascii()) both.AddNonAscii();
      return set == both;
    };
    return !known_ || is_both_cases_of('k') || is_both_cases_of('s');
  }

  Node ToNode(bool negated) && {
    ByteSet set = known_ ? set_ : ByteSet::Any();
    if (negated && known_) {
      set.Invert();
      set.AddNonAscii();
    }
    set.Remove('\n');  // which never matches
    Node node = Node::OneOf(set, /*exact=*/known_);
    if (few_ && !negated) node.affixes = Affixes::Exactly(std::move(strings_));
    return node;
  }

 private:
  ByteSet set_;
  bool known_ = true;  // set_ holds all members, and no more ASCII characters than that
  bool few_ = true;    // strings_ holds all members
  StringSet strings_;
};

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
  bool unbounded() const { return unbounded_; }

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
    LiteralRun run;
    AppendUtf8(c, &run.text);
    run.folded = ignore_case && IsAsciiLetter(c);
    run.cased = !ignore_case && IsAsciiLetter(c);
    std::string folded = run.text;
    if (c < 0x80) folded[0] = static_cast<char>(FoldAscii(static_cast<unsigned char>(c)));
    WindowFacts window = WindowFacts::Empty();
    for (const char byte : run.text) {
      ByteSet set = ByteSet::Of(static_cast<unsigned char>(byte));
      if (ignore_case) set.FoldCase();
      window = Concat(window, WindowFacts::Byte(set, /*exact=*/c < 0x80));
    }
    return {.affixes = Affixes::Exactly({std::move(folded)}),
            .literals = LiteralFacts::Exactly(std::move(run)),
            .window = std::move(window)};
  }

  Node ParseAlternation(bool ignore_case, int depth) {
    if (depth > kMaxDepth) return Fail();
    // "(?i)" holds to the end of the group, across "|".
    Node node = ParseSequence(&ignore_case, depth);
    while (!failed_ && Eat("|")) node = Alternate(std::move(node), ParseSequence(&ignore_case, depth));
    return node;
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
      if (const auto times = EatRepetition()) {
        if (!last) return Fail();
        if (!times->max) unbounded_ = true;
        last = Repeat(*std::move(last), *times);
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

  // Reads "*", "+", "?" or "{n,m}" and a lazy marker, if that is what is next.
  std::optional<Repetition> EatRepetition() {
    Repetition times{.min = 0, .max = std::nullopt};
    const std::string_view start = rest_;
    if (Eat("*")) {
      // Any number, even none.
    } else if (Eat("+")) {
      times.min = 1;
    } else if (Eat("?")) {
      times.max = 1;
    } else if (Eat("{")) {
      const auto min = EatNumber();
      const auto max = min && Eat(",") ? EatNumber() : min;
      if (!min || !Eat("}")) {  // not a repetition, so "{" is an ordinary character
        rest_ = start;
        return std::nullopt;
      }
      times = {.min = *min, .max = max};
    } else {
      return std::nullopt;
    }
    Eat("?");
    return times;
  }

  Node ParseAtom(bool ignore_case) {
    if (Eat(".")) return Node::OneOf(ByteSet::Any(), /*exact=*/false);
    if (Eat("^")) return Node::Assertion(LiteralRun::ZeroWidth(Edge::kLineEdge, Edge::kNone, true));
    if (Eat("$")) return Node::Assertion(LiteralRun::ZeroWidth(Edge::kNone, Edge::kLineEdge, true));
    if (Eat("[")) return ParseClass(ignore_case);
    if (!rest_.starts_with('\\')) return Character(NextRune(), ignore_case);
    if (Eat("\\b")) return Node::Assertion(LiteralRun::ZeroWidth(Edge::kWordBoundary, Edge::kNone, true));
    if (Eat("\\B")) return Node::Assertion(LiteralRun::ZeroWidth(Edge::kNone, Edge::kNone, false));
    if (Eat("\\A") || Eat("\\z")) {
      line_by_line_ = true;
      return Node::Assertion(LiteralRun::ZeroWidth(Edge::kNone, Edge::kNone, false));
    }
    if (Eat("\\C")) {  // any byte, even a newline
      line_by_line_ = true;
      return Node::Unknown();
    }
    ClassMembers named;
    if (EatNamedClass(ignore_case, &named)) return std::move(named).ToNode(/*negated=*/false);
    const auto c = ParseEscape();
    return c ? Character(*c, ignore_case) : Fail();
  }

  // Reads \d, \pL, \p{Greek} and so on, and adds them to `members`.
  bool EatNamedClass(bool ignore_case, ClassMembers* members) {
    if (rest_.size() < 2 || rest_[0] != '\\') return false;
    const char kind = rest_[1];
    switch (kind) {
      case 'd':
      case 'D':
      case 's':
      case 'S':
      case 'w':
      case 'W': {
        rest_.remove_prefix(2);
        // The names of the POSIX classes that hold the same ASCII characters,
        // except that \s leaves out the vertical tab.
        const char lower = static_cast<char>(kind | 0x20);
        ByteSet set = *PosixClass(lower == 'd' ? "digit" : lower == 's' ? "space" : "word");
        if (lower == 's') set.Remove('\v');
        AddNamed(set, /*negated=*/kind != lower, ignore_case, members);
        return true;
      }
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
        members->AddUnknown();
        return true;
      default:
        return false;
    }
  }

  // Reads "[:alpha:]" or "[:^alpha:]" within a class.
  bool EatPosixClass(bool ignore_case, ClassMembers* members) {
    if (!rest_.starts_with("[:")) return false;
    const size_t close = rest_.find(":]", 2);
    if (close == std::string_view::npos) return false;
    std::string_view name = rest_.substr(2, close - 2);
    rest_.remove_prefix(close + 2);
    const bool negated = name.starts_with('^');
    if (negated) name.remove_prefix(1);
    if (const auto set = PosixClass(name)) {
      AddNamed(*set, negated, ignore_case, members);
    } else {
      members->AddUnknown();
    }
    return true;
  }

  void AddNamed(ByteSet set, bool negated, bool ignore_case, ClassMembers* members) {
    if (ignore_case) {
      // Some letters outside ASCII are variants of "k" and "s".
      folds_case_ = true;
      set.FoldCase();
    }
    if (negated) {
      set.Invert();
      set.AddNonAscii();
    }
    members->AddSet(set);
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
    ClassMembers members;
    for (bool first = true; first || !rest_.starts_with(']'); first = false) {
      if (failed_ || rest_.empty()) return Fail();
      if (EatPosixClass(ignore_case, &members) || EatNamedClass(ignore_case, &members)) continue;
      const auto low = ParseClassCharacter();
      auto high = low;
      if (rest_.size() >= 2 && rest_[0] == '-' && rest_[1] != ']') {
        rest_.remove_prefix(1);
        high = ParseClassCharacter();
      }
      if (!low || !high || *high < *low) return Fail();
      members.AddRange(*low, *high, ignore_case);
    }
    rest_.remove_prefix(1);
    if (members.MayFoldCase(negated)) folds_case_ = true;
    return std::move(members).ToNode(negated);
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
  bool unbounded_ = false;
};

}  // namespace

Plan MakePlan(std::string_view pattern, const PlanOptions& options) {
  Parser parser(pattern, options.ignore_case);
  std::optional<Node> node;
  if (options.literal) {
    node = parser.ParseLiteral();
    if (parser.failed()) node.reset();
  } else {
    node = parser.Parse();
  }
  if (!node) {
    return {.query = TrigramQuery::All(),
            .literals = {},
            .window = {},
            .folds_case = true,
            .line_by_line = true,
            .unbounded = true};
  }

  node->affixes.Open();
  node->affixes.Shrink();
  return {
      .query = std::move(node->affixes.query),
      .literals = node->literals.run ? node->literals.run->ToLiterals(/*whole=*/true) : std::move(node->literals.best),
      .window = std::move(node->window.best),
      .folds_case = parser.folds_case(),
      .line_by_line = parser.line_by_line(),
      .unbounded = parser.unbounded(),
  };
}

}  // namespace trawl
