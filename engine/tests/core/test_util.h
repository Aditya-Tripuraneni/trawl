#pragma once

#include <unistd.h>

#include <atomic>
#include <cstddef>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <iterator>
#include <memory>
#include <string>
#include <string_view>
#include <vector>

#include "absl/crc/crc32c.h"
#include "core/builder.h"
#include "core/segment.h"
#include "gtest/gtest.h"

namespace trawl::testing {

struct Doc {
  std::string repo;
  std::string path;
  std::string content;
};

class TempDir {
 public:
  TempDir() {
    static std::atomic<int> next{0};
    path_ = std::filesystem::temp_directory_path() /
            ("trawl-test-" + std::to_string(::getpid()) + "-" + std::to_string(next++));
    std::filesystem::create_directories(path_);
  }
  ~TempDir() { std::filesystem::remove_all(path_); }
  std::string file(const std::string& name) const { return (path_ / name).string(); }

 private:
  std::filesystem::path path_;
};

inline void Build(const std::string& path, const std::vector<Doc>& docs, const SegmentIdentity& identity = {}) {
  auto builder = SegmentBuilder::Create(path, identity);
  ASSERT_TRUE(builder.ok()) << builder.status();
  for (const Doc& d : docs) {
    auto status = (*builder)->Add(d.repo, d.path, d.content);
    ASSERT_TRUE(status.ok()) << status;
  }
  auto status = (*builder)->Finish();
  ASSERT_TRUE(status.ok()) << status;
}

inline std::shared_ptr<const Segment> BuildAndOpen(const TempDir& dir, const std::vector<Doc>& docs) {
  const std::string path = dir.file("test.seg");
  Build(path, docs);
  auto segment = Segment::Open(path);
  EXPECT_TRUE(segment.ok()) << segment.status();
  return segment.ok() ? *segment : nullptr;
}

inline std::string ReadFile(const std::string& path) {
  std::ifstream in(path, std::ios::binary);
  return {std::istreambuf_iterator<char>(in), {}};
}

inline void WriteFile(const std::string& path, const std::string& bytes) {
  std::ofstream(path, std::ios::binary) << bytes;
}

// Corrects the checksums of a segment that was changed, so that it looks as if a
// buggy builder had written it.
inline void FixChecksums(std::string* bytes) {
  SegmentHeader header;
  std::memcpy(&header, bytes->data(), sizeof(header));
  const auto checksum = [&](uint64_t offset, uint64_t length) {
    return static_cast<uint32_t>(absl::ComputeCrc32c(std::string_view(*bytes).substr(offset, length)));
  };
  for (SectionEntry& s : header.sections) s.crc = checksum(s.offset, PadTo8(s.length));
  std::memcpy(bytes->data(), &header, sizeof(header));
  header.header_crc = checksum(0, offsetof(SegmentHeader, header_crc));
  std::memcpy(bytes->data(), &header, sizeof(header));
}

}  // namespace trawl::testing
