#include "core/ranker.h"

#include <algorithm>
#include <array>
#include <cstddef>

namespace trawl {
namespace {

// How many of a file's matching lines are examined.
constexpr uint32_t kLinesForRanking = 32;

bool IsWholeWord(std::string_view line, ByteRange r) {
  if (r.begin == r.end) return false;
  const bool starts = r.begin == 0 || !IsWordByte(line[r.begin - 1]) || !IsWordByte(line[r.begin]);
  const bool ends = r.end == line.size() || !IsWordByte(line[r.end]) || !IsWordByte(line[r.end - 1]);
  return starts && ends;
}

// Guesses whether the line defines the matched name, without parsing the
// language: either a defining keyword comes right before it, or it looks like
// the first line of a C function.
bool LooksLikeDefinition(std::string_view line, ByteRange r) {
  size_t end = r.begin;
  while (end > 0 && (line[end - 1] == ' ' || line[end - 1] == '\t')) --end;
  size_t begin = end;
  while (begin > 0 && (IsWordByte(line[begin - 1]) || line[begin - 1] == '#')) --begin;
  static constexpr std::array<std::string_view, 19> kKeywords = {
      "#define", "class", "const",  "def",       "enum",   "fn",    "func", "function", "interface", "let",
      "macro",   "mod",   "module", "namespace", "struct", "trait", "type", "union",    "var"};
  const std::string_view before = line.substr(begin, end - begin);
  const bool is_use = line.ends_with(';') && !line.starts_with("type");
  if (end < r.begin && std::find(kKeywords.begin(), kKeywords.end(), before) != kKeywords.end()) {
    // "struct page *p;" uses the name; "struct page {" defines it.
    const bool c_tag = before == "struct" || before == "union" || before == "enum" || before == "class";
    return c_tag ? line.find('{', r.end) != std::string_view::npos || r.end == line.size() : true;
  }
  const bool starts_at_margin = !line.empty() && IsWordByte(line.front());
  const bool takes_arguments = r.end < line.size() && line[r.end] == '(';
  return starts_at_margin && takes_arguments && r.begin > 0 && !is_use;
}

}  // namespace

void Ranker::See(std::string_view line) {
  if (definition_ || lines_seen_ == kLinesForRanking) return;
  ++lines_seen_;
  const auto r = matcher_.FindInLine(line);
  if (!r || !IsWholeWord(line, *r)) return;
  whole_word_ = true;
  definition_ = LooksLikeDefinition(line, *r);
}

double Ranker::Score(const DocView& doc) const {
  const std::string_view name = doc.path.substr(doc.path.rfind('/') + 1);
  double score = 0;
  if (definition_) score += 8;
  if (const auto r = matcher_.FindInLine(name); r && r->begin != r->end) score += IsWholeWord(name, *r) ? 4 : 2;
  if (whole_word_) score += 1;
  return score + 1.0 / (1.0 + static_cast<double>(doc.path.size()));
}

}  // namespace trawl
