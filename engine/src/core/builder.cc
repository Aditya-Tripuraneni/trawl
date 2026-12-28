#include "core/builder.h"

#include <fcntl.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cstring>
#include <limits>
#include <utility>

#include "absl/strings/str_cat.h"
#include "core/postings.h"
#include "core/trigram.h"

namespace trawl {
namespace {

constexpr size_t kTrigramSpace = size_t{1} << 24;
constexpr uint64_t kMax32 = std::numeric_limits<uint32_t>::max();

// U+212A KELVIN SIGN folds to "k" and U+017F LONG S folds to "s". No other
// non-ASCII character folds to an ASCII letter.
bool HasExoticFold(std::string_view text) {
  return text.find("\xE2\x84\xAA") != std::string_view::npos || text.find("\xC5\xBF") != std::string_view::npos;
}

template <typename T>
std::string_view AsBytes(const std::vector<T>& v) {
  return {reinterpret_cast<const char*>(v.data()), v.size() * sizeof(T)};
}

}  // namespace

SegmentBuilder::SegmentBuilder(std::string path)
    : path_(std::move(path)), temp_path_(absl::StrCat(path_, ".tmp.", ::getpid())), slot_of_(kTrigramSpace, 0) {}

SegmentBuilder::~SegmentBuilder() {
  if (file_ != nullptr) {
    std::fclose(file_);
    ::unlink(temp_path_.c_str());
  }
}

absl::StatusOr<std::unique_ptr<SegmentBuilder>> SegmentBuilder::Create(const std::string& path,
                                                                        const SegmentIdentity& identity) {
  if (auto s = CheckIdentity(identity); !s.ok()) return s;
  std::unique_ptr<SegmentBuilder> builder(new SegmentBuilder(path));
  identity.generation.copy(builder->header_.generation, sizeof(SegmentHeader::generation));
  builder->header_.shard = identity.shard;
  builder->header_.shard_count = identity.shard_count;
  builder->file_ = std::fopen(builder->temp_path_.c_str(), "wb");
  if (builder->file_ == nullptr) {
    return absl::ErrnoToStatus(errno, absl::StrCat("creating ", builder->temp_path_));
  }
  // Reserves room for the header, which can only be filled in at the end.
  if (auto s = builder->Write({reinterpret_cast<const char*>(&builder->header_), sizeof(SegmentHeader)}); !s.ok()) {
    return s;
  }
  return builder;
}

absl::Status SegmentBuilder::Write(std::string_view bytes) {
  if (!bytes.empty() && std::fwrite(bytes.data(), 1, bytes.size(), file_) != bytes.size()) {
    return absl::ErrnoToStatus(errno, absl::StrCat("writing ", temp_path_));
  }
  written_ += bytes.size();
  return absl::OkStatus();
}

uint32_t SegmentBuilder::InternString(std::string_view s) {
  const auto offset = static_cast<uint32_t>(strings_.size());
  strings_.append(s);
  return offset;
}

absl::Status SegmentBuilder::Add(std::string_view repo, std::string_view path, std::string_view content) {
  if (file_ == nullptr) return absl::FailedPreconditionError("the segment is already finished");
  if (content.size() > kMax32) return absl::InvalidArgumentError(absl::StrCat(path, " is over 4 GiB"));
  if (docs_.size() >= kMax32 || chunks_.size() + content.size() / kChunkBytes >= kMax32 - 1 ||
      strings_.size() + repo.size() + path.size() > kMax32) {
    return absl::ResourceExhaustedError("too many files for one segment");
  }

  auto [repo_it, is_new] = repo_offsets_.try_emplace(repo, 0);
  if (is_new) repo_it->second = InternString(repo);

  const auto id = static_cast<uint32_t>(docs_.size());
  docs_.push_back(DocRecord{
      .content_offset = written_ - sizeof(SegmentHeader),
      .content_length = static_cast<uint32_t>(content.size()),
      .repo_offset = repo_it->second,
      .repo_length = static_cast<uint32_t>(repo.size()),
      .path_offset = InternString(path),
      .path_length = static_cast<uint32_t>(path.size()),
      .reserved = 0,
  });
  content_crc_ = absl::ExtendCrc32c(content_crc_, content);
  if (auto s = Write(content); !s.ok()) return s;
  AddChunks(id, content);
  return absl::OkStatus();
}

void SegmentBuilder::AddChunks(uint32_t doc, std::string_view content) {
  uint32_t first_line = 1;
  size_t begin = 0;
  do {
    size_t end = content.size();
    if (end - begin > kChunkBytes) {
      // Cut after the last newline that fits. A line longer than a chunk stays
      // whole.
      size_t newline = content.rfind('\n', begin + kChunkBytes - 1);
      if (newline == std::string_view::npos || newline < begin) newline = content.find('\n', begin);
      if (newline != std::string_view::npos) end = newline + 1;
    }
    const std::string_view text = content.substr(begin, end - begin);
    const auto id = static_cast<uint32_t>(chunks_.size());
    chunks_.push_back({.doc = doc,
                       .begin = static_cast<uint32_t>(begin),
                       .end = static_cast<uint32_t>(end),
                       .first_line = first_line});
    IndexChunk(id, text);
    first_line += static_cast<uint32_t>(std::count(text.begin(), text.end(), '\n'));
    begin = end;
  } while (begin < content.size());
}

void SegmentBuilder::IndexChunk(uint32_t id, std::string_view text) {
  if (HasExoticFold(text)) exotic_.push_back(id);
  uint32_t window = 0;
  uint32_t run = 0;  // bytes in the window since the last newline
  for (const char c : text) {
    if (c == '\n') {
      run = 0;
      continue;
    }
    window = ((window << 8) | FoldAscii(static_cast<unsigned char>(c))) & 0xFFFFFF;
    if (++run < 3) continue;
    uint32_t& slot = slot_of_[window];
    if (slot == 0) {
      postings_.emplace_back();
      last_chunk_.push_back(0);
      slot = static_cast<uint32_t>(postings_.size());
    }
    if (last_chunk_[slot - 1] != id + 1) {
      last_chunk_[slot - 1] = id + 1;
      postings_[slot - 1].push_back(id);
    }
  }
}

absl::Status SegmentBuilder::WriteSection(SectionId id, std::string_view bytes) {
  static constexpr char kZeros[8] = {};
  const std::string_view padding(kZeros, PadTo8(bytes.size()) - bytes.size());
  header_.sections[id] = SectionEntry{
      .offset = written_,
      .length = bytes.size(),
      .crc = static_cast<uint32_t>(absl::ExtendCrc32c(absl::ComputeCrc32c(bytes), padding)),
      .reserved = 0,
  };
  if (auto s = Write(bytes); !s.ok()) return s;
  return Write(padding);
}

absl::Status SegmentBuilder::Finish() {
  if (file_ == nullptr) return absl::FailedPreconditionError("the segment is already finished");

  // The contents are already on disk; close that section off.
  const uint64_t content_length = written_ - sizeof(SegmentHeader);
  const std::string padding(PadTo8(content_length) - content_length, '\0');
  header_.sections[kContents] = SectionEntry{
      .offset = sizeof(SegmentHeader),
      .length = content_length,
      .crc = static_cast<uint32_t>(absl::ExtendCrc32c(content_crc_, padding)),
      .reserved = 0,
  };
  if (auto s = Write(padding); !s.ok()) return s;

  std::vector<uint32_t> keys;
  std::vector<uint64_t> offsets;
  std::vector<uint32_t> counts;
  std::string postings;
  uint64_t posting_count = 0;
  keys.reserve(postings_.size());
  for (uint32_t trigram = 0; trigram < kTrigramSpace; ++trigram) {
    const uint32_t slot = slot_of_[trigram];
    if (slot == 0) continue;
    std::vector<uint32_t>& ids = postings_[slot - 1];
    keys.push_back(trigram);
    offsets.push_back(postings.size());
    counts.push_back(static_cast<uint32_t>(ids.size()));
    posting_count += ids.size();
    EncodePostings(ids, &postings);
    std::vector<uint32_t>().swap(ids);
  }
  offsets.push_back(postings.size());

  for (const auto& [id, bytes] : {
           std::pair{kDocs, AsBytes(docs_)},
           std::pair{kChunks, AsBytes(chunks_)},
           std::pair{kStrings, std::string_view(strings_)},
           std::pair{kKeys, AsBytes(keys)},
           std::pair{kOffsets, AsBytes(offsets)},
           std::pair{kCounts, AsBytes(counts)},
           std::pair{kPostings, std::string_view(postings)},
           std::pair{kExotic, AsBytes(exotic_)},
       }) {
    if (auto s = WriteSection(id, bytes); !s.ok()) return s;
  }

  std::memcpy(header_.magic, kSegmentMagic, sizeof(header_.magic));
  header_.version = kSegmentVersion;
  header_.doc_count = static_cast<uint32_t>(docs_.size());
  header_.chunk_count = static_cast<uint32_t>(chunks_.size());
  header_.trigram_count = static_cast<uint32_t>(keys.size());
  header_.posting_count = posting_count;
  header_.file_size = written_;
  const auto* header_bytes = reinterpret_cast<const char*>(&header_);
  header_.header_crc = static_cast<uint32_t>(absl::ComputeCrc32c({header_bytes, offsetof(SegmentHeader, header_crc)}));

  const auto failed = [&](std::string_view what) {
    return absl::ErrnoToStatus(errno, absl::StrCat(what, " ", temp_path_));
  };
  if (std::fseek(file_, 0, SEEK_SET) != 0) return failed("seeking in");
  if (std::fwrite(header_bytes, sizeof(header_), 1, file_) != 1) return failed("writing");
  if (std::fflush(file_) != 0) return failed("flushing");
  if (::fsync(::fileno(file_)) != 0) return failed("syncing");
  if (std::rename(temp_path_.c_str(), path_.c_str()) != 0) return failed("renaming");
  std::fclose(std::exchange(file_, nullptr));
  return absl::OkStatus();
}

}  // namespace trawl
