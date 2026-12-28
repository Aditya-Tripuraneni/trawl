#include "core/searcher.h"

#include <algorithm>
#include <array>
#include <memory>
#include <iterator>
#include <string_view>
#include <tuple>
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

// The chunks that have to be searched.
class ChunkList {
 public:
  ChunkList(const Segment& segment, Candidates candidates)
      : all_(candidates.all), count_(all_ ? segment.chunk_count() : candidates.chunks.size()),
        chunks_(std::move(candidates.chunks)) {}

  size_t size() const { return count_; }
  uint32_t operator[](size_t i) const { return all_ ? static_cast<uint32_t>(i) : chunks_[i]; }

 private:
  bool all_;
  size_t count_;
  std::vector<uint32_t> chunks_;
};

struct Hit {
  uint32_t doc;
  uint32_t lines;
  double score;
  size_t first_chunk;  // the file's part of the ChunkList
  size_t last_chunk;   // one past the end
};

// Adds up to a score whose parts are easy to explain: a definition beats a
// match in the file name, which beats a whole word. Short paths break ties.
class Ranker {
 public:
  void See(std::string_view line, const LineMatcher& matcher) {
    if (definition_ || lines_seen_ == kLinesForRanking) return;
    ++lines_seen_;
    const auto r = matcher.FindInLine(line);
    if (!r || !IsWholeWord(line, *r)) return;
    whole_word_ = true;
    definition_ = LooksLikeDefinition(line, *r);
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
  uint32_t lines_seen_ = 0;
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

// Roughly what a file adds to the size of a response.
size_t RenderedBytes(const FileMatch& file) {
  size_t bytes = file.repo.size() + file.path.size() + 32;
  for (const LineMatch& line : file.lines) bytes += line.text.size() + 8 * line.ranges.size() + 16;
  return bytes;
}

// One search, holding what its steps share.
class Searcher {
 public:
  Searcher(const Segment& segment, const SearchOptions& options, const LineMatcher& matcher, FileFilter filter,
           const std::function<bool()>& cancelled)
      : segment_(segment), options_(options), matcher_(matcher), filter_(std::move(filter)), cancelled_(cancelled),
        chunks_(segment, FindCandidates()) {}

  absl::StatusOr<SearchResult> Run() {
    if (auto s = FindHits(); !s.ok()) return s;
    KeepBest();
    if (auto s = Render(); !s.ok()) return s;
    return std::move(result_);
  }

 private:
  // The chunks the index could not rule out, including those whose case
  // folding the index does not cover.
  Candidates FindCandidates() const {
    Candidates candidates = Evaluate(matcher_.plan().query, segment_);
    const auto exotic = segment_.exotic_chunks();
    if (candidates.all || !matcher_.plan().folds_case || exotic.empty()) return candidates;
    std::vector<uint32_t> merged;
    merged.reserve(candidates.chunks.size() + exotic.size());
    std::set_union(candidates.chunks.begin(), candidates.chunks.end(), exotic.begin(), exotic.end(),
                   std::back_inserter(merged));
    candidates.chunks = std::move(merged);
    return candidates;
  }

  bool IsExotic(uint32_t chunk) const {
    const auto exotic = segment_.exotic_chunks();
    return std::binary_search(exotic.begin(), exotic.end(), chunk);
  }

  absl::Status FindHits() {
    size_t unchecked_bytes = kBytesPerCheck;  // check before the first file
    size_t unchecked_files = 0;
    for (size_t i = 0; i < chunks_.size();) {
      if (unchecked_bytes >= kBytesPerCheck || unchecked_files >= kFilesPerCheck) {
        unchecked_bytes = unchecked_files = 0;
        if (cancelled_ && cancelled_()) return absl::CancelledError("the search was cancelled");
        if (options_.stop_at && std::chrono::steady_clock::now() >= *options_.stop_at) {
          result_.incomplete = true;
          return absl::OkStatus();
        }
      }
      if (chunks_[i] >= segment_.chunk_count()) break;
      const uint32_t id = segment_.chunk(chunks_[i]).doc;
      const DocView doc = segment_.doc(id);
      const bool accepted = filter_.Accepts(doc);
      ++unchecked_files;

      Hit hit{.doc = id, .lines = 0, .score = 0, .first_chunk = i, .last_chunk = i};
      Ranker ranker;
      for (; i < chunks_.size() && chunks_[i] < segment_.chunk_count(); ++i) {
        const ChunkRecord& chunk = segment_.chunk(chunks_[i]);
        if (chunk.doc != id) break;
        if (!accepted) continue;
        const std::string_view text = doc.content.substr(chunk.begin, chunk.end - chunk.begin);
        unchecked_bytes += text.size();
        matcher_.ForEachLine(text, IsExotic(chunks_[i]), [&](size_t begin, size_t end) {
          ++hit.lines;
          ranker.See(text.substr(begin, end - begin), matcher_);
          return true;
        });
      }
      hit.last_chunk = i;
      result_.files_scanned += accepted;
      if (hit.lines == 0) continue;
      hit.score = ranker.Score(doc, matcher_);
      result_.lines_matched += hit.lines;
      ++result_.files_matched;
      hits_.push_back(hit);
    }
    return absl::OkStatus();
  }

  void KeepBest() {
    const auto better = [&](const Hit& a, const Hit& b) {
      if (a.score != b.score) return a.score > b.score;
      const DocView x = segment_.doc(a.doc);
      const DocView y = segment_.doc(b.doc);
      return std::tie(x.repo, x.path) < std::tie(y.repo, y.path);
    };
    const size_t keep = std::min<size_t>(options_.max_files, hits_.size());
    std::partial_sort(hits_.begin(), hits_.begin() + static_cast<ptrdiff_t>(keep), hits_.end(), better);
    hits_.resize(keep);
  }

  absl::Status Render() {
    result_.files.reserve(hits_.size());
    size_t rendered = 0;
    for (const Hit& hit : hits_) {
      if (cancelled_ && cancelled_()) return absl::CancelledError("the search was cancelled");
      result_.files.push_back(RenderFile(hit, rendered < kMaxRenderedBytes ? options_.max_lines_per_file : 0));
      rendered += RenderedBytes(result_.files.back());
    }
    return absl::OkStatus();
  }

  FileMatch RenderFile(const Hit& hit, uint32_t max_lines) const {
    const DocView doc = segment_.doc(hit.doc);
    FileMatch out{.doc = hit.doc,
                  .repo = std::string(doc.repo),
                  .path = std::string(doc.path),
                  .matching_lines = hit.lines,
                  .score = hit.score,
                  .lines = {}};
    for (size_t i = hit.first_chunk; i < hit.last_chunk && out.lines.size() < max_lines; ++i) {
      const ChunkRecord& chunk = segment_.chunk(chunks_[i]);
      const std::string_view text = doc.content.substr(chunk.begin, chunk.end - chunk.begin);
      uint32_t number = chunk.first_line;
      size_t counted_to = 0;
      matcher_.ForEachLine(text, IsExotic(chunks_[i]), [&](size_t begin, size_t end) {
        number += static_cast<uint32_t>(std::count(text.begin() + counted_to, text.begin() + begin, '\n'));
        counted_to = begin;
        out.lines.push_back(RenderLine(text.substr(begin, end - begin), number, matcher_));
        return out.lines.size() < max_lines;
      });
    }
    return out;
  }

  const Segment& segment_;
  const SearchOptions& options_;
  const LineMatcher& matcher_;
  FileFilter filter_;
  const std::function<bool()>& cancelled_;
  const ChunkList chunks_;
  std::vector<Hit> hits_;
  SearchResult result_;
};

}  // namespace

absl::StatusOr<SearchResult> Search(const Segment& segment, const SearchOptions& options,
                                    const std::function<bool()>& cancelled) {
  const auto matcher = LineMatcher::Create(options);
  if (!matcher.ok()) return matcher.status();
  auto filter = FileFilter::Create(options);
  if (!filter.ok()) return filter.status();
  return Searcher(segment, options, **matcher, *std::move(filter), cancelled).Run();
}

}  // namespace trawl
