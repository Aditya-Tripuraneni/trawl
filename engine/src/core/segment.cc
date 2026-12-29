#include "core/segment.h"

#include <fcntl.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cstring>
#include <functional>

#include "absl/cleanup/cleanup.h"
#include "absl/crc/crc32c.h"
#include "absl/status/status.h"
#include "absl/strings/ascii.h"
#include "absl/strings/str_cat.h"

namespace trawl {
namespace {

bool StrictlyIncreasing(std::span<const uint32_t> v) {
  return std::adjacent_find(v.begin(), v.end(), std::greater_equal<>()) == v.end();
}

}  // namespace

absl::Status CheckIdentity(const SegmentIdentity& identity) {
  const auto allowed = [](unsigned char c) { return absl::ascii_isalnum(c) || c == '.' || c == '_' || c == '-'; };
  if (identity.generation.size() > sizeof(SegmentHeader::generation) ||
      !std::all_of(identity.generation.begin(), identity.generation.end(), allowed)) {
    return absl::InvalidArgumentError(
        "the generation must be at most 32 letters, digits, dots, dashes and underscores");
  }
  if (identity.shard >= identity.shard_count) {
    return absl::InvalidArgumentError(
        absl::StrCat("there is no shard ", identity.shard, " among ", identity.shard_count, ", counting from 0"));
  }
  return absl::OkStatus();
}

absl::StatusOr<std::shared_ptr<const Segment>> Segment::Open(const std::string& path) {
  const int fd = ::open(path.c_str(), O_RDONLY | O_CLOEXEC);
  if (fd < 0) return absl::ErrnoToStatus(errno, absl::StrCat("opening ", path));
  const absl::Cleanup close_fd = [fd] { ::close(fd); };

  struct stat st;
  if (::fstat(fd, &st) != 0) return absl::ErrnoToStatus(errno, absl::StrCat("reading ", path));
  const auto size = static_cast<size_t>(st.st_size);
  if (size < sizeof(SegmentHeader)) return absl::DataLossError(absl::StrCat(path, ": too short"));

  void* base = ::mmap(nullptr, size, PROT_READ, MAP_PRIVATE, fd, 0);
  if (base == MAP_FAILED) return absl::ErrnoToStatus(errno, absl::StrCat("mapping ", path));
  std::shared_ptr<Segment> segment(new Segment(static_cast<const char*>(base), size));
  if (auto s = segment->Validate(); !s.ok()) {
    return absl::Status(s.code(), absl::StrCat(path, ": ", s.message()));
  }
  return segment;
}

Segment::~Segment() { ::munmap(const_cast<char*>(base_), size_); }

template <typename T>
std::span<const T> Segment::SectionAs(SectionId id) const {
  const SectionEntry& s = header_->sections[id];
  return {reinterpret_cast<const T*>(base_ + s.offset), s.length / sizeof(T)};
}

absl::Status Segment::Validate() {
  header_ = reinterpret_cast<const SegmentHeader*>(base_);
  if (std::memcmp(header_->magic, kSegmentMagic, sizeof(kSegmentMagic)) != 0) {
    return absl::DataLossError("not a trawl segment");
  }
  // Before the checksum, whose place depends on the version.
  if (header_->version != kSegmentVersion) {
    return absl::FailedPreconditionError(
        absl::StrCat("format version ", header_->version, ", expected ", kSegmentVersion));
  }
  const auto header_crc = absl::ComputeCrc32c({base_, offsetof(SegmentHeader, header_crc)});
  if (static_cast<uint32_t>(header_crc) != header_->header_crc) {
    return absl::DataLossError("damaged header");
  }
  if (header_->file_size != size_) return absl::DataLossError("wrong file size");
  identity_ = {
      .generation = {header_->generation, ::strnlen(header_->generation, sizeof(header_->generation))},
      .shard = header_->shard,
      .shard_count = header_->shard_count,
  };
  if (auto s = CheckIdentity(identity_); !s.ok()) return absl::DataLossError(s.message());

  // Sections must follow one another exactly, so no byte goes unchecked.
  uint64_t expected_offset = sizeof(SegmentHeader);
  for (const SectionEntry& s : header_->sections) {
    if (s.offset != expected_offset || s.length > size_ || PadTo8(s.length) > size_ - s.offset) {
      return absl::DataLossError("bad section layout");
    }
    if (static_cast<uint32_t>(absl::ComputeCrc32c({base_ + s.offset, PadTo8(s.length)})) != s.crc) {
      return absl::DataLossError("checksum mismatch");
    }
    expected_offset += PadTo8(s.length);
  }
  if (expected_offset != size_) return absl::DataLossError("bad section layout");

  docs_ = SectionAs<DocRecord>(kDocs);
  chunks_ = SectionAs<ChunkRecord>(kChunks);
  keys_ = SectionAs<uint32_t>(kKeys);
  offsets_ = SectionAs<uint64_t>(kOffsets);
  counts_ = SectionAs<uint32_t>(kCounts);
  exotic_ = SectionAs<uint32_t>(kExotic);

  // The checksums rule out accidents. These checks also keep a file written by
  // a buggy builder from sending the reader out of bounds.
  const uint64_t trigrams = header_->trigram_count;
  if (docs_.size() != header_->doc_count || chunks_.size() != header_->chunk_count || keys_.size() != trigrams ||
      counts_.size() != trigrams || offsets_.size() != trigrams + 1) {
    return absl::DataLossError("inconsistent counts");
  }
  const uint64_t content_bytes = header_->sections[kContents].length;
  const uint64_t string_bytes = header_->sections[kStrings].length;
  for (const DocRecord& d : docs_) {
    if (d.content_offset > content_bytes || d.content_length > content_bytes - d.content_offset ||
        uint64_t{d.repo_offset} + d.repo_length > string_bytes ||
        uint64_t{d.path_offset} + d.path_length > string_bytes) {
      return absl::DataLossError("file record out of bounds");
    }
  }
  // The chunks of a file must cover it from end to end, in whole lines. Text
  // outside them would be left out of every search without a word.
  auto chunk = chunks_.begin();
  for (uint32_t doc = 0; doc < docs_.size(); ++doc) {
    const char* const content = base_ + header_->sections[kContents].offset + docs_[doc].content_offset;
    const uint32_t length = docs_[doc].content_length;
    uint32_t covered = 0;
    uint32_t last_line = 0;
    do {
      if (chunk == chunks_.end() || chunk->doc != doc || chunk->begin != covered || chunk->end < covered ||
          chunk->end > length || chunk->first_line <= last_line || (covered > 0 && content[covered - 1] != '\n')) {
        return absl::DataLossError("the chunks do not match the files");
      }
      covered = chunk->end;
      last_line = chunk->first_line;
      ++chunk;
    } while (covered < length);
  }
  if (chunk != chunks_.end()) return absl::DataLossError("the chunks do not match the files");
  if (!StrictlyIncreasing(keys_) || !std::is_sorted(offsets_.begin(), offsets_.end()) ||
      offsets_.back() != header_->sections[kPostings].length) {
    return absl::DataLossError("bad trigram dictionary");
  }
  // A chunk that a list leaves out would be left out of searches, too.
  const char* const postings = base_ + header_->sections[kPostings].offset;
  for (size_t i = 0; i < keys_.size(); ++i) {
    const std::string_view list(postings + offsets_[i], offsets_[i + 1] - offsets_[i]);
    if (!PostingCursor::IsValidList(list, counts_[i], header_->chunk_count)) {
      return absl::DataLossError("bad posting list");
    }
  }
  if (!StrictlyIncreasing(exotic_) || (!exotic_.empty() && exotic_.back() >= chunks_.size())) {
    return absl::DataLossError("bad chunk list");
  }
  return absl::OkStatus();
}

DocView Segment::doc(uint32_t id) const {
  const DocRecord& d = docs_[id];
  const char* strings = base_ + header_->sections[kStrings].offset;
  const char* contents = base_ + header_->sections[kContents].offset;
  return {
      .repo = {strings + d.repo_offset, d.repo_length},
      .path = {strings + d.path_offset, d.path_length},
      .content = {contents + d.content_offset, d.content_length},
  };
}

std::optional<size_t> Segment::IndexOf(uint32_t trigram) const {
  const auto it = std::lower_bound(keys_.begin(), keys_.end(), trigram);
  if (it == keys_.end() || *it != trigram) return std::nullopt;
  return static_cast<size_t>(it - keys_.begin());
}

std::optional<PostingCursor> Segment::Find(uint32_t trigram) const {
  const auto i = IndexOf(trigram);
  if (!i) return std::nullopt;
  const char* postings = base_ + header_->sections[kPostings].offset;
  return PostingCursor({postings + offsets_[*i], offsets_[*i + 1] - offsets_[*i]}, counts_[*i]);
}

uint32_t Segment::Frequency(uint32_t trigram) const {
  const auto i = IndexOf(trigram);
  return i ? counts_[*i] : 0;
}

SegmentStats Segment::stats() const {
  return {
      .file_bytes = size_,
      .content_bytes = header_->sections[kContents].length,
      .posting_bytes = header_->sections[kPostings].length,
      .posting_count = header_->posting_count,
      .doc_count = header_->doc_count,
      .chunk_count = header_->chunk_count,
      .trigram_count = header_->trigram_count,
  };
}

}  // namespace trawl
