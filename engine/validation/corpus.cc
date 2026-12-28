#include "corpus.h"

#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"
#include "core/builder.h"

namespace trawl::validation {

// This is part of the definition of a correct answer, so it is written out
// here rather than borrowed from the engine: a line ends at a newline or at the
// end of the file, and a final newline does not start another line.
Corpus::Corpus(std::shared_ptr<const Segment> segment) : segment_(std::move(segment)) {
  for (uint32_t doc = 0; doc < segment_->doc_count(); ++doc) {
    const std::string_view content = segment_->doc(doc).content;
    uint32_t number = 0;
    for (size_t begin = 0; begin < content.size();) {
      size_t end = content.find('\n', begin);
      if (end == std::string_view::npos) end = content.size();
      lines_.push_back({.doc = doc, .number = ++number, .text = content.substr(begin, end - begin)});
      begin = end + 1;
    }
  }
}

absl::StatusOr<Corpus> Corpus::Build(const std::string& path, const std::vector<Document>& documents) {
  auto builder = SegmentBuilder::Create(path);
  if (!builder.ok()) return builder.status();
  for (const Document& d : documents) {
    if (auto s = (*builder)->Add("validation", d.path, d.content); !s.ok()) return s;
  }
  if (auto s = (*builder)->Finish(); !s.ok()) return s;
  auto segment = Segment::Open(path);
  if (!segment.ok()) return segment.status();

  if ((*segment)->doc_count() != documents.size()) return absl::InternalError("the segment lost files");
  for (uint32_t i = 0; i < documents.size(); ++i) {
    const DocView doc = (*segment)->doc(i);
    if (doc.path != documents[i].path || doc.content != documents[i].content) {
      return absl::InternalError(absl::StrCat("the segment changed file ", i));
    }
  }
  return Corpus(*std::move(segment));
}

std::vector<Document> Corpus::Documents() const {
  std::vector<Document> out;
  out.reserve(segment_->doc_count());
  for (uint32_t i = 0; i < segment_->doc_count(); ++i) {
    const DocView doc = segment_->doc(i);
    out.push_back({.path = std::string(doc.path), .content = std::string(doc.content)});
  }
  return out;
}

}  // namespace trawl::validation
