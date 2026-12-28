#include "segment_image.h"

#include <unistd.h>

#include <algorithm>
#include <array>
#include <cstdlib>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <map>
#include <string_view>

#include "absl/crc/crc32c.h"
#include "absl/strings/ascii.h"
#include "absl/strings/str_cat.h"
#include "core/postings.h"
#include "core/trigram.h"

namespace trawl::fuzzing {
namespace {

template <typename T>
void AppendRaw(const T& value, std::string* out) {
  out->append(reinterpret_cast<const char*>(&value), sizeof(value));
}

// Where each chunk of `text` ends.
std::vector<size_t> ChunkEnds(std::string_view text, size_t lines_per_chunk) {
  std::vector<size_t> ends;
  size_t lines = 0;
  for (size_t i = 0; i < text.size(); ++i) {
    if (text[i] == '\n' && ++lines % lines_per_chunk == 0) ends.push_back(i + 1);
  }
  if (ends.empty() || ends.back() != text.size()) ends.push_back(text.size());
  return ends;
}

uint32_t Checksum(const char* data, uint64_t size) {
  return static_cast<uint32_t>(absl::ComputeCrc32c({data, static_cast<size_t>(size)}));
}

uint32_t CountOf(const SegmentHeader& header, SectionId id, size_t item) {
  return static_cast<uint32_t>(header.sections[id].length / item);
}

}  // namespace

std::string MakeImage(const std::vector<std::string>& files, size_t lines_per_chunk) {
  std::array<std::string, kSectionCount> sections;
  std::map<uint32_t, std::vector<uint32_t>> postings;
  uint32_t chunk = 0;
  for (uint32_t doc = 0; doc < files.size(); ++doc) {
    const std::string& text = files[doc];
    const std::string path = absl::StrCat("f", doc);
    DocRecord record = {};
    record.content_offset = sections[kContents].size();
    record.content_length = static_cast<uint32_t>(text.size());
    record.path_offset = static_cast<uint32_t>(sections[kStrings].size());
    record.path_length = static_cast<uint32_t>(path.size());
    AppendRaw(record, &sections[kDocs]);
    sections[kStrings] += path;
    sections[kContents] += text;

    size_t begin = 0;
    for (const size_t end : ChunkEnds(text, lines_per_chunk)) {
      const std::string lower = absl::AsciiStrToLower(text.substr(begin, end - begin));
      const auto first_line =
          static_cast<uint32_t>(1 + std::count(text.begin(), text.begin() + static_cast<ptrdiff_t>(begin), '\n'));
      AppendRaw(ChunkRecord{.doc = doc,
                            .begin = static_cast<uint32_t>(begin),
                            .end = static_cast<uint32_t>(end),
                            .first_line = first_line},
                &sections[kChunks]);
      for (size_t i = 0; i + 2 < lower.size(); ++i) {
        const auto byte = [&](size_t k) { return static_cast<unsigned char>(lower[k]); };
        if (byte(i) == '\n' || byte(i + 1) == '\n' || byte(i + 2) == '\n') continue;
        std::vector<uint32_t>& ids = postings[Trigram(byte(i), byte(i + 1), byte(i + 2))];
        if (ids.empty() || ids.back() != chunk) ids.push_back(chunk);
      }
      if (lower.find("\u212A") != std::string::npos || lower.find("\u017F") != std::string::npos) {
        AppendRaw(chunk, &sections[kExotic]);
      }
      ++chunk;
      begin = end;
    }
  }
  for (const auto& [trigram, ids] : postings) {
    AppendRaw(trigram, &sections[kKeys]);
    AppendRaw(uint64_t{sections[kPostings].size()}, &sections[kOffsets]);
    AppendRaw(static_cast<uint32_t>(ids.size()), &sections[kCounts]);
    EncodePostings(ids, &sections[kPostings]);
  }
  AppendRaw(uint64_t{sections[kPostings].size()}, &sections[kOffsets]);

  SegmentHeader header = {};
  std::string image(sizeof(header), '\0');
  for (size_t id = 0; id < kSectionCount; ++id) {
    header.sections[id].length = sections[id].size();
    image += sections[id];
    image.resize(PadTo8(image.size()));
  }
  std::memcpy(image.data(), &header, sizeof(header));
  RepairHeader(reinterpret_cast<uint8_t*>(image.data()), image.size());
  return image;
}

void RepairHeader(uint8_t* image, size_t size) {
  SegmentHeader header;
  std::memcpy(&header, image, sizeof(header));
  std::memcpy(header.magic, kSegmentMagic, sizeof(header.magic));
  header.version = kSegmentVersion;
  header.file_size = size;
  // Nearly every change to these is refused at once, and then nothing else is
  // tested. CheckIdentity() has tests of its own.
  std::memset(header.generation, 0, sizeof(header.generation));
  header.shard = 0;
  header.shard_count = 1;
  // Sections stay as long as they claim to be, as far as there is room. The
  // last one takes what is left, since they have to fill the file.
  uint64_t offset = sizeof(header);
  for (size_t id = 0; id < kSectionCount; ++id) {
    SectionEntry& s = header.sections[id];
    const uint64_t room = size - offset;
    s.offset = offset;
    const bool fits = s.length <= room && PadTo8(s.length) <= room;
    if (id + 1 == kSectionCount) {
      if (!fits || PadTo8(s.length) != room) s.length = room;
    } else if (!fits) {
      s.length = room / 8 * 8;
    }
    s.crc = Checksum(reinterpret_cast<const char*>(image) + offset, std::min(PadTo8(s.length), room));
    offset += PadTo8(s.length);
  }
  header.doc_count = CountOf(header, kDocs, sizeof(DocRecord));
  header.chunk_count = CountOf(header, kChunks, sizeof(ChunkRecord));
  header.trigram_count = CountOf(header, kKeys, sizeof(uint32_t));
  header.header_crc = Checksum(reinterpret_cast<const char*>(&header), offsetof(SegmentHeader, header_crc));
  std::memcpy(image, &header, sizeof(header));
}

absl::StatusOr<std::shared_ptr<const Segment>> OpenImage(const void* image, size_t size) {
  // One file per process, written over each time. The segment that had it
  // mapped must be gone by then.
  static const std::string path =
      (std::filesystem::temp_directory_path() / absl::StrCat("trawl-fuzz-", ::getpid(), ".seg")).string();
  static const int registered = std::atexit([] { ::unlink(path.c_str()); });
  (void)registered;
  std::ofstream(path, std::ios::binary | std::ios::trunc)
      .write(static_cast<const char*>(image), static_cast<std::streamsize>(size));
  return Segment::Open(path);
}

}  // namespace trawl::fuzzing
