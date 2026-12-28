#include "core/searcher.h"

#include <algorithm>
#include <array>
#include <memory>
#include <string_view>
#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"
#include "core/matcher.h"
#include "core/trigram_query.h"
#include "re2/re2.h"

namespace trawl {
namespace {

// How much text to search between checks for cancellation and the time.
constexpr size_t kBytesPerCheck = size_t{1} << 20;
constexpr size_t kFilesPerCheck = 256;
// How many of a file's matching lines are examined for ranking.
constexpr uint32_t kLinesForRanking = 32;

bool IsWordByte(char c) {
  return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_';
}

absl::StatusOr<std::unique_ptr<RE2>> CompileFilter(std::string_view name, const std::string& pattern) {
  if (pattern.empty()) return nullptr;
  if (pattern.size() > kMaxPatternBytes) {
    return absl::InvalidArgumentError(absl::StrCat("the ", name, " filter is over ", kMaxPatternBytes, " bytes"));
  }
  auto re = std::make_unique<RE2>(pattern, RE2::Quiet);
  if (!re->ok()) return absl::InvalidArgumentError(absl::StrCat("bad ", name, " filter: ", re->error()));
  return re;
}

// Decides which files a search covers at all.
class FileFilter {
 public:
  static absl::StatusOr<FileFilter> Create(const SearchOptions& options) {
    auto repo = CompileFilter("repository", options.repo_filter);
    if (!repo.ok()) return repo.status();
    auto path = CompileFilter("file", options.path_filter);
    if (!path.ok()) return path.status();
    return FileFilter(*std::move(repo), *std::move(path));
  }

  bool Accepts(const DocView& doc) {
    if (repo_ && doc.repo.data() != last_repo_.data()) {
      // Files of one repository share its name's storage, so this runs rarely.
      last_repo_ = doc.repo;
      last_repo_accepted_ = RE2::PartialMatch(doc.repo, *repo_);
    }
    return last_repo_accepted_ && (!path_ || RE2::PartialMatch(doc.path, *path_));
  }

 private:
  FileFilter(std::unique_ptr<RE2> repo, std::unique_ptr<RE2> path) : repo_(std::move(repo)), path_(std::move(path)) {}

  std::unique_ptr<RE2> repo_;
  std::unique_ptr<RE2> path_;
  std::string_view last_repo_;
  bool last_repo_accepted_ = true;
};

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
      "#define", "class", "const", "def",       "enum",  "fn",    "func", "function", "interface", "let",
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

struct Hit {
  uint32_t doc;
  uint32_t lines;
  double score;
};

// Adds up to a score whose parts are easy to explain: a definition beats a
// match in the file name, which beats a whole word. Short paths break ties.
class Ranker {
 public:
  void See(std::string_view line, ByteRange r) {
    whole_word_ |= IsWholeWord(line, r);
    if (!definition_ && IsWholeWord(line, r)) definition_ = LooksLikeDefinition(line, r);
  }

  double Score(const DocView& doc, const LineMatcher& matcher) const {
    const std::string_view name = doc.path.substr(doc.path.rfind('/') + 1);
    double score = 0;
    if (definition_) score += 8;
    if (const auto r = matcher.FindInLine(name); r && r->begin != r->end) score += IsWholeWord(name, *r) ? 4 : 2;
    if (whole_word_) score += 1;
    return score + 1.0 / (1.0 + static_cast<double>(doc.path.size()));
  }

 private:
  bool whole_word_ = false;
  bool definition_ = false;
};

// The longest prefix of at most `limit` bytes that does not split a character.
size_t CutPoint(std::string_view s, size_t limit) {
  if (s.size() <= limit) return s.size();
  size_t cut = limit;
  while (cut > limit - 4 && (static_cast<unsigned char>(s[cut]) & 0xC0) == 0x80) --cut;
  return (static_cast<unsigned char>(s[cut]) & 0xC0) == 0x80 ? limit : cut;
}

LineMatch RenderLine(std::string_view line, uint32_t number, const LineMatcher& matcher) {
  const size_t cut = CutPoint(line, kMaxLineBytes);
  LineMatch out{.number = number, .text = std::string(line.substr(0, cut)), .ranges = {}, .truncated = cut < line.size()};
  for (size_t from = 0; out.ranges.size() < kMaxRangesPerLine;) {
    const auto r = matcher.FindInLine(line, from);
    if (!r || r->begin >= cut) break;
    if (r->begin == r->end) {
      from = r->end + 1;
      continue;
    }
    out.ranges.push_back({r->begin, std::min(r->end, static_cast<uint32_t>(cut))});
    from = r->end;
  }
  return out;
}

FileMatch RenderFile(const Hit& hit, const DocView& doc, bool exotic, const LineMatcher& matcher, uint32_t max_lines) {
  FileMatch out{.doc = hit.doc,
                .repo = std::string(doc.repo),
                .path = std::string(doc.path),
                .matching_lines = hit.lines,
                .score = hit.score,
                .lines = {}};
  if (max_lines == 0) return out;
  uint32_t number = 1;
  size_t counted_to = 0;
  matcher.ForEachLine(doc.content, exotic, [&](const LineMatcher::Hit& h) {
    number += static_cast<uint32_t>(
        std::count(doc.content.begin() + counted_to, doc.content.begin() + h.line_begin, '\n'));
    counted_to = h.line_begin;
    out.lines.push_back(RenderLine(doc.content.substr(h.line_begin, h.line_end - h.line_begin), number, matcher));
    return out.lines.size() < max_lines;
  });
  return out;
}

// Roughly what a file adds to the size of a response.
size_t RenderedBytes(const FileMatch& file) {
  size_t bytes = file.repo.size() + file.path.size() + 32;
  for (const LineMatch& line : file.lines) bytes += line.text.size() + 8 * line.ranges.size() + 16;
  return bytes;
}

// The files the index could not rule out, including those whose case folding
// the index does not cover.
Candidates FindCandidates(const Segment& segment, const Plan& plan) {
  Candidates candidates = Evaluate(plan.query, segment);
  const auto exotic = segment.exotic_docs();
  if (candidates.all || !plan.folds_case || exotic.empty()) return candidates;
  std::vector<uint32_t> merged;
  merged.reserve(candidates.docs.size() + exotic.size());
  std::set_union(candidates.docs.begin(), candidates.docs.end(), exotic.begin(), exotic.end(),
                 std::back_inserter(merged));
  candidates.docs = std::move(merged);
  return candidates;
}

}  // namespace

absl::StatusOr<SearchResult> Search(const Segment& segment, const SearchOptions& options,
                                    const std::function<bool()>& cancelled) {
  const auto matcher = LineMatcher::Create(options);
  if (!matcher.ok()) return matcher.status();
  auto filter = FileFilter::Create(options);
  if (!filter.ok()) return filter.status();

  const Candidates candidates = FindCandidates(segment, (*matcher)->plan());
  const size_t candidate_count = candidates.all ? segment.doc_count() : candidates.docs.size();
  const auto exotic_docs = segment.exotic_docs();
  const auto is_exotic = [&](uint32_t doc) {
    return std::binary_search(exotic_docs.begin(), exotic_docs.end(), doc);
  };

  SearchResult result;
  std::vector<Hit> hits;
  size_t unchecked_bytes = kBytesPerCheck;  // check before the first file
  size_t unchecked_files = 0;
  for (size_t i = 0; i < candidate_count; ++i) {
    if (unchecked_bytes >= kBytesPerCheck || unchecked_files >= kFilesPerCheck) {
      unchecked_bytes = unchecked_files = 0;
      if (cancelled && cancelled()) return absl::CancelledError("the search was cancelled");
      if (options.stop_at && std::chrono::steady_clock::now() >= *options.stop_at) {
        result.incomplete = true;
        break;
      }
    }
    const uint32_t id = candidates.all ? static_cast<uint32_t>(i) : candidates.docs[i];
    if (id >= segment.doc_count()) break;
    const DocView doc = segment.doc(id);
    ++unchecked_files;
    if (!filter->Accepts(doc)) continue;
    unchecked_bytes += doc.content.size();
    ++result.files_scanned;

    uint32_t lines = 0;
    Ranker ranker;
    (*matcher)->ForEachLine(doc.content, is_exotic(id), [&](const LineMatcher::Hit& h) {
      if (++lines <= kLinesForRanking) {
        ranker.See(doc.content.substr(h.line_begin, h.line_end - h.line_begin), h.first);
      }
      return true;
    });
    if (lines == 0) continue;
    result.lines_matched += lines;
    hits.push_back({.doc = id, .lines = lines, .score = ranker.Score(doc, **matcher)});
  }
  result.files_matched = hits.size();

  const auto better = [&](const Hit& a, const Hit& b) {
    if (a.score != b.score) return a.score > b.score;
    const DocView x = segment.doc(a.doc);
    const DocView y = segment.doc(b.doc);
    return std::tie(x.repo, x.path) < std::tie(y.repo, y.path);
  };
  const size_t keep = std::min<size_t>(options.max_files, hits.size());
  std::partial_sort(hits.begin(), hits.begin() + static_cast<ptrdiff_t>(keep), hits.end(), better);
  hits.resize(keep);
  result.files.reserve(keep);
  size_t rendered = 0;
  for (const Hit& hit : hits) {
    if (cancelled && cancelled()) return absl::CancelledError("the search was cancelled");
    const uint32_t max_lines = rendered < kMaxRenderedBytes ? options.max_lines_per_file : 0;
    result.files.push_back(RenderFile(hit, segment.doc(hit.doc), is_exotic(hit.doc), **matcher, max_lines));
    rendered += RenderedBytes(result.files.back());
  }
  return result;
}

}  // namespace trawl
