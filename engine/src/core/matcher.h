// Finds the matching lines of one file.
//
// There are four ways to do it, and the plan decides which is safe. From
// fastest to slowest:
//
//   the pattern is a fixed string     look for the string, no regex engine
//   every match contains a string     look for the string, then run RE2 on
//                                     just the lines that have it
//   neither                           run RE2 over the whole file at once
//   the pattern cares about the       run RE2 on every line separately
//   edges of the text
//
// All four give the answer that the last one defines.
#pragma once

#include <memory>
#include <optional>
#include <string_view>

#include "absl/status/statusor.h"
#include "core/literal.h"
#include "core/planner.h"
#include "core/searcher.h"
#include "re2/re2.h"

namespace trawl {

// The lines of a text, where a trailing newline does not start another line.
std::string_view WithoutFinalNewline(std::string_view content);

class LineMatcher {
 public:
  static absl::StatusOr<std::unique_ptr<LineMatcher>> Create(const SearchOptions& options);

  struct Hit {
    size_t line_begin;
    size_t line_end;  // without the newline
    ByteRange first;  // the first match, relative to line_begin
  };

  // Calls `visit(const Hit&)` for each matching line in order, until it
  // returns false. `exotic` says that the file is in Segment::exotic_docs().
  template <typename Visit>
  void ForEachLine(std::string_view content, bool exotic, Visit visit) const;

  // The first match within a single line, at or after `from`.
  std::optional<ByteRange> FindInLine(std::string_view line, size_t from = 0) const;

  const Plan& plan() const { return plan_; }

 private:
  enum class Strategy { kLiteral, kLiteralThenRegex, kWholeFile, kLineByLine };

  LineMatcher(Plan plan, std::unique_ptr<RE2> regex);

  Plan plan_;
  std::unique_ptr<RE2> regex_;
  std::optional<LiteralFinder> finder_;
  Strategy strategy_;
};

template <typename Visit>
void LineMatcher::ForEachLine(std::string_view content, bool exotic, Visit visit) const {
  if (content.empty()) return;
  const std::string_view text = WithoutFinalNewline(content);
  Strategy strategy = strategy_;
  // The literal finder folds only ASCII letters, which is not enough here.
  if (exotic && plan_.folds_case) {
    strategy = plan_.line_by_line ? Strategy::kLineByLine : Strategy::kWholeFile;
  }

  for (size_t pos = 0; pos <= text.size();) {
    size_t at = pos;  // somewhere in the next line worth looking at
    ByteRange found{0, 0};
    bool confirmed = false;
    if (strategy == Strategy::kLiteral || strategy == Strategy::kLiteralThenRegex) {
      at = finder_->Find(text, pos);
      if (at == LiteralFinder::npos) return;
    } else if (strategy == Strategy::kWholeFile) {
      absl::string_view match;
      if (!regex_->Match(text, pos, text.size(), RE2::UNANCHORED, &match, 1)) return;
      at = static_cast<size_t>(match.data() - text.data());
      found = {0, static_cast<uint32_t>(match.size())};
      confirmed = true;
    }

    // `pos` is always the start of a line, so the search back stops there.
    size_t begin = at;
    while (begin > pos && text[begin - 1] != '\n') --begin;
    size_t end = text.find('\n', at);
    if (end == std::string_view::npos) end = text.size();

    if (strategy == Strategy::kLiteral) {
      found = {static_cast<uint32_t>(at - begin), static_cast<uint32_t>(at - begin + finder_->size())};
      confirmed = true;
    } else if (strategy == Strategy::kWholeFile) {
      const auto offset = static_cast<uint32_t>(at - begin);
      found = {offset, offset + found.end};
    } else if (const auto match = FindInLine(text.substr(begin, end - begin))) {
      found = *match;
      confirmed = true;
    }
    if (confirmed && !visit(Hit{.line_begin = begin, .line_end = end, .first = found})) return;
    pos = end + 1;
  }
}

}  // namespace trawl
