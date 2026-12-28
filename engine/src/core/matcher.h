// Finds the matching lines of a piece of text.
//
// There are several ways to do it, and the plan decides which are safe. From
// fastest to slowest:
//
//   kLiteral        The pattern is a fixed string, perhaps with word or line
//                   boundaries. Look for it; no regex engine needed.
//   kWindow         The pattern is a run of bytes from certain sets, or a line
//                   has a match exactly if it has such a run. Look for that.
//   kLiteralFirst   Every match contains one of a few strings. Look for those,
//                   then run RE2 on just the lines that have one.
//   kWindowFirst    The same with a run of bytes from certain sets.
//   kWholeText      Run RE2 over all of the text at once.
//   kLineByLine     Run RE2 on every line separately. Needed when the pattern
//                   can tell a line from a text.
//
// All of them give the answer that the last one defines. Which one is quickest
// is estimated from how common the bytes involved are in source code. If that
// turns out wrong for some text, the search of it goes on with kWholeText.
//
// With a large pattern, RE2 may be given only a few kilobytes at once; see
// kMaxRegexWork. It gets a longer line in pieces. A match in a piece is one in
// the line, since RE2 is told what surrounds the piece. To miss none, the pieces
// overlap by the length of the longest match. If that is over half a piece, or
// there is no longest one, they overlap by half. Then a line in which no piece has
// a match may still have a longer one, and is left out.
#pragma once

#include <cstdint>
#include <memory>
#include <optional>
#include <string_view>

#include "absl/functional/function_ref.h"
#include "absl/status/statusor.h"
#include "core/literal.h"
#include "core/planner.h"
#include "core/searcher.h"
#include "core/window.h"
#include "re2/re2.h"

namespace trawl {

enum class Strategy { kLiteral, kWindow, kLiteralFirst, kWindowFirst, kWholeText, kLineByLine };

// `simd` says whether the finders can use vector instructions.
Strategy ChooseStrategy(const Plan& plan, bool simd);

inline bool IsWordByte(char c) {
  return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_';
}

// What LineMatcher::ForEachLine did.
struct MatchWork {
  uint64_t regex_calls = 0;
  uint64_t regex_bytes = 0;
  // Whether it left out a line that may have a match; see the top of this file.
  bool skipped_lines = false;
};

class LineMatcher {
 public:
  static absl::StatusOr<std::unique_ptr<LineMatcher>> Create(const SearchOptions& options);

  // A matcher for another thread, without planning again. RE2 objects can be
  // shared, but then the threads contend for a lock on every line; compiling
  // the pattern once for each of them is far cheaper.
  std::unique_ptr<LineMatcher> Clone() const;

  // Calls `visit(begin, end)` with the bounds of each matching line, without
  // its newline, in order, until it returns false. `text` must consist of
  // whole lines. `exotic` says that it is in Segment::exotic_chunks(). Adds what
  // it does to `work`. Each piece of a long line can take RE2 as long as a whole
  // chunk, so `stop` is asked between them, and ends the search by returning true.
  template <typename Visit>
  void ForEachLine(
      std::string_view text, bool exotic, MatchWork& work, Visit visit,
      absl::FunctionRef<bool()> stop = [] { return false; }) const;

  // The first match within a single line, at or after `from`. Finds nothing in
  // a line that RE2 may not be given at once, even if ForEachLine() finds it.
  std::optional<ByteRange> FindInLine(std::string_view line, size_t from = 0) const;

  const Plan& plan() const { return *plan_; }

 private:
  LineMatcher(std::shared_ptr<const Plan> plan, std::unique_ptr<RE2> regex);

  Strategy StrategyFor(std::string_view text, bool exotic) const;
  // Runs RE2 over everything, which is always right.
  Strategy RegexOnly(std::string_view text) const {
    return plan_->line_by_line || text.size() > max_regex_bytes_ ? Strategy::kLineByLine : Strategy::kWholeText;
  }
  // Whether what FindCandidate() finds still has to be checked.
  static bool NeedsConfirming(Strategy strategy);
  // A place in the next line that may match, or npos if there is none.
  size_t FindCandidate(Strategy strategy, std::string_view text, size_t from, MatchWork& work) const;
  size_t FindWholeLiteral(std::string_view text, size_t from) const;
  bool EdgesHold(std::string_view text, size_t begin, size_t end) const;
  // Whether RE2 finds a match in `line`, or nothing if `stop` returned true.
  std::optional<bool> Matches(std::string_view line, absl::FunctionRef<bool()> stop, MatchWork& work) const;

  static constexpr size_t npos = std::string_view::npos;

  // In the time that RE2 takes to turn down one line on its own, it gets
  // through about this much text in one go.
  static constexpr size_t kBytesPerMiss = 128;
  // Misses are not counted against a strategy before this much text.
  static constexpr size_t kPatienceBytes = 2048;

  std::shared_ptr<const Plan> plan_;
  std::unique_ptr<RE2> regex_;
  size_t max_regex_bytes_;  // how much text RE2 may be given at once
  size_t overlap_;          // of the pieces of a longer line
  bool pieces_tell_all_;    // no match is too long for that
  Strategy strategy_;
  std::optional<LiteralFinder> one_literal_;
  std::optional<MultiLiteralFinder> many_literals_;
  std::optional<WindowFinder> window_;
};

template <typename Visit>
void LineMatcher::ForEachLine(std::string_view text, bool exotic, MatchWork& work, Visit visit,
                              absl::FunctionRef<bool()> stop) const {
  if (text.empty()) return;
  // A final newline ends the last line rather than starting another.
  if (text.ends_with('\n')) text.remove_suffix(1);

  Strategy strategy = StrategyFor(text, exotic);
  size_t misses = 0;
  for (size_t line = 0; line <= text.size();) {
    const size_t at = FindCandidate(strategy, text, line, work);
    if (at == npos) return;
    size_t begin = at;
    while (begin > line && text[begin - 1] != '\n') --begin;
    size_t end = text.find('\n', at);
    if (end == npos) end = text.size();
    bool matches = true;
    if (NeedsConfirming(strategy)) {
      const std::optional<bool> answer = Matches(text.substr(begin, end - begin), stop, work);
      if (!answer) return;
      matches = *answer;
    }
    if (matches) {
      if (!visit(begin, end)) return;
    } else if (++misses * kBytesPerMiss > end + kPatienceBytes) {
      strategy = RegexOnly(text);
    }
    line = end + 1;
  }
}

}  // namespace trawl
