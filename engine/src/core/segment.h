// A segment is one immutable, memory-mapped index file covering one shard.
//
//   header    magic, version, identity, counts, and {offset, length, CRC32C}
//             per section
//   contents  the raw bytes of every file, back to back
//   docs      one DocRecord per file
//   chunks    one ChunkRecord per chunk
//   strings   repository names and paths
//   keys      sorted trigrams
//   offsets   where each trigram's posting list starts (one extra at the end)
//   counts    how many ids each list holds
//   postings  the encoded lists
//   exotic    ids of chunks holding a non-ASCII character that case-folds to an
//             ASCII letter (see planner.h)
//
// Posting lists hold chunk ids, not file ids. A chunk is a run of whole lines,
// about kChunkBytes long, and most files are a single one. A match never spans
// lines, so it lies within one chunk, and that is all of a large file that has
// to be read. Without chunks, the few huge files in a codebase contain almost
// every trigram between them and get scanned from end to end by every search.
//
// Open() checks every checksum and every offset, so a damaged file is refused
// up front. The one thing left for later is what the posting lists hold: they
// are decoded only when they are needed, and checked then.
#pragma once

#include <bit>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <optional>
#include <span>
#include <string>
#include <string_view>

#include "absl/status/status.h"
#include "absl/status/statusor.h"
#include "core/postings.h"

namespace trawl {

static_assert(std::endian::native == std::endian::little, "the segment format is little-endian and read in place");

inline constexpr char kSegmentMagic[8] = {'T', 'R', 'A', 'W', 'L', 'S', 'G', '1'};
inline constexpr uint32_t kSegmentVersion = 2;

enum SectionId : uint32_t {
  kContents,
  kDocs,
  kChunks,
  kStrings,
  kKeys,
  kOffsets,
  kCounts,
  kPostings,
  kExotic,
  kSectionCount,
};

struct SectionEntry {
  uint64_t offset;
  uint64_t length;  // without the zero padding up to 8 bytes
  uint32_t crc;     // covers the padding too
  uint32_t reserved;
};

// Which part of which index a segment is. It travels with the file, so that a
// server given the wrong one can be noticed: a search that covers one shard
// twice and another not at all returns wrong totals and no error.
struct SegmentIdentity {
  std::string generation;  // names the index build; at most 32 of [A-Za-z0-9._-]
  uint32_t shard = 0;
  uint32_t shard_count = 1;
};
absl::Status CheckIdentity(const SegmentIdentity& identity);

struct SegmentHeader {
  char magic[8];
  uint32_t version;
  uint32_t doc_count;
  uint32_t trigram_count;
  uint32_t chunk_count;
  uint64_t posting_count;
  uint64_t file_size;
  char generation[32];  // padded with zeros
  uint32_t shard;
  uint32_t shard_count;
  SectionEntry sections[kSectionCount];
  uint32_t reserved2;
  uint32_t header_crc;  // covers everything before it
};
static_assert(sizeof(SegmentHeader) == 304);

struct DocRecord {
  uint64_t content_offset;
  uint32_t content_length;
  uint32_t repo_offset;
  uint32_t repo_length;
  uint32_t path_offset;
  uint32_t path_length;
  uint32_t reserved;
};
static_assert(sizeof(DocRecord) == 32);

inline constexpr uint32_t kChunkBytes = 8 << 10;

struct ChunkRecord {
  uint32_t doc;
  uint32_t begin;  // offsets into the file
  uint32_t end;
  uint32_t first_line;  // the number of its first line, from 1
};
static_assert(sizeof(ChunkRecord) == 16);

inline constexpr uint64_t PadTo8(uint64_t n) { return (n + 7) & ~uint64_t{7}; }

struct DocView {
  std::string_view repo;
  std::string_view path;
  std::string_view content;
};

struct SegmentStats {
  uint64_t file_bytes;
  uint64_t content_bytes;
  uint64_t posting_bytes;
  uint64_t posting_count;
  uint32_t doc_count;
  uint32_t chunk_count;
  uint32_t trigram_count;
  // Everything except the file contents themselves.
  uint64_t index_bytes() const { return file_bytes - content_bytes; }
};

class Segment {
 public:
  static absl::StatusOr<std::shared_ptr<const Segment>> Open(const std::string& path);
  ~Segment();
  Segment(const Segment&) = delete;
  Segment& operator=(const Segment&) = delete;

  const SegmentIdentity& identity() const { return identity_; }

  uint32_t doc_count() const { return header_->doc_count; }
  DocView doc(uint32_t id) const;

  // Every file has at least one chunk. Chunks are ordered by file.
  uint32_t chunk_count() const { return header_->chunk_count; }
  const ChunkRecord& chunk(uint32_t id) const { return chunks_[id]; }

  // The chunks containing a trigram, or nullopt if none do.
  std::optional<PostingCursor> Find(uint32_t trigram) const;
  // The length of that list, without setting up a cursor.
  uint32_t Frequency(uint32_t trigram) const;

  std::span<const uint32_t> exotic_chunks() const { return exotic_; }
  SegmentStats stats() const;

 private:
  Segment(const char* base, size_t size) : base_(base), size_(size) {}
  absl::Status Validate();
  template <typename T>
  std::span<const T> SectionAs(SectionId id) const;
  std::optional<size_t> IndexOf(uint32_t trigram) const;

  const char* base_;
  size_t size_;
  const SegmentHeader* header_ = nullptr;
  SegmentIdentity identity_;
  std::span<const DocRecord> docs_;
  std::span<const ChunkRecord> chunks_;
  std::span<const uint32_t> keys_;
  std::span<const uint64_t> offsets_;
  std::span<const uint32_t> counts_;
  std::span<const uint32_t> exotic_;
};

}  // namespace trawl
