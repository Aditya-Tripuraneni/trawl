#pragma once

#include <cstdint>
#include <cstdio>
#include <memory>
#include <string>
#include <string_view>
#include <vector>

#include "absl/container/flat_hash_map.h"
#include "absl/crc/crc32c.h"
#include "absl/status/status.h"
#include "absl/status/statusor.h"
#include "core/segment.h"

namespace trawl {

// Writes a segment. File contents go straight to disk as they are added; only
// the posting lists are held in memory. The result appears under its final name
// only once it is complete, so a crash never leaves a half-written segment.
class SegmentBuilder {
 public:
  static absl::StatusOr<std::unique_ptr<SegmentBuilder>> Create(const std::string& path,
                                                                 const SegmentIdentity& identity = {});
  ~SegmentBuilder();
  SegmentBuilder(const SegmentBuilder&) = delete;
  SegmentBuilder& operator=(const SegmentBuilder&) = delete;

  absl::Status Add(std::string_view repo, std::string_view path, std::string_view content);
  absl::Status Finish();

  uint32_t doc_count() const { return static_cast<uint32_t>(docs_.size()); }

 private:
  explicit SegmentBuilder(std::string path);
  absl::Status Write(std::string_view bytes);
  absl::Status WriteSection(SectionId id, std::string_view bytes);
  void AddChunks(uint32_t doc, std::string_view content);
  void IndexChunk(uint32_t id, std::string_view text);
  uint32_t InternString(std::string_view s);

  std::string path_;
  std::string temp_path_;
  std::FILE* file_ = nullptr;
  uint64_t written_ = 0;
  absl::crc32c_t content_crc_{0};
  SegmentHeader header_ = {};

  std::vector<DocRecord> docs_;
  std::vector<ChunkRecord> chunks_;
  std::string strings_;
  absl::flat_hash_map<std::string, uint32_t> repo_offsets_;
  std::vector<uint32_t> exotic_;

  std::vector<uint32_t> slot_of_;                // trigram -> slot + 1, 0 if unseen
  std::vector<std::vector<uint32_t>> postings_;  // by slot
  std::vector<uint32_t> last_chunk_;             // by slot: last id added + 1
};

}  // namespace trawl
