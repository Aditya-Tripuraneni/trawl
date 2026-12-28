#include "core/segment.h"

#include <algorithm>
#include <cstring>
#include <functional>
#include <map>
#include <random>
#include <set>

#include "absl/status/status.h"
#include "core/trigram.h"
#include "test_util.h"

namespace trawl {
namespace {

using testing::BuildAndOpen;
using testing::Doc;
using testing::TempDir;

std::vector<uint32_t> Ids(const Segment& s, const char* t) {
  std::vector<uint32_t> out;
  auto cursor = s.Find(Trigram(t[0], t[1], t[2]));
  if (!cursor) return out;
  for (; cursor->Valid(); cursor->Next()) out.push_back(cursor->Id());
  return out;
}

TEST(Segment, RoundTrip) {
  TempDir dir;
  const std::vector<Doc> docs = {
      {"linux", "a.c", "int main(void)\n"},
      {"linux", "empty.c", ""},
      {"go", "b.go", "func Main() {}\n"},
      {"go", "short", "ab"},
  };
  auto segment = BuildAndOpen(dir, docs);
  ASSERT_NE(segment, nullptr);
  ASSERT_EQ(segment->doc_count(), docs.size());
  for (uint32_t i = 0; i < docs.size(); ++i) {
    EXPECT_EQ(segment->doc(i).repo, docs[i].repo);
    EXPECT_EQ(segment->doc(i).path, docs[i].path);
    EXPECT_EQ(segment->doc(i).content, docs[i].content);
  }
  EXPECT_EQ(Ids(*segment, "mai"), (std::vector<uint32_t>{0, 2})) << "trigrams are case-folded";
  EXPECT_EQ(Ids(*segment, "int"), (std::vector<uint32_t>{0}));
  EXPECT_EQ(Ids(*segment, "zzz"), (std::vector<uint32_t>{}));
  EXPECT_EQ(segment->Frequency(Trigram('m', 'a', 'i')), 2u);
  EXPECT_EQ(segment->Frequency(Trigram('z', 'z', 'z')), 0u);
}

TEST(Segment, KnowsWhichPartOfWhichIndexItIs) {
  TempDir dir;
  const std::string path = dir.file("a.seg");
  auto builder = SegmentBuilder::Create(path, {.generation = "c96608bde6020c53", .shard = 2, .shard_count = 8});
  ASSERT_TRUE(builder.ok()) << builder.status();
  ASSERT_TRUE((*builder)->Finish().ok());
  auto segment = Segment::Open(path);
  ASSERT_TRUE(segment.ok()) << segment.status();
  EXPECT_EQ((*segment)->identity().generation, "c96608bde6020c53");
  EXPECT_EQ((*segment)->identity().shard, 2u);
  EXPECT_EQ((*segment)->identity().shard_count, 8u);
}

TEST(SegmentBuilder, RefusesAnImpossibleIdentity) {
  TempDir dir;
  for (const SegmentIdentity& bad : {
           SegmentIdentity{.generation = "g", .shard = 2, .shard_count = 2},
           SegmentIdentity{.generation = "g", .shard = 0, .shard_count = 0},
           SegmentIdentity{.generation = std::string(33, 'g')},
           SegmentIdentity{.generation = "a/b"},
           SegmentIdentity{.generation = "caf\xE9"},
       }) {
    EXPECT_FALSE(SegmentBuilder::Create(dir.file("a.seg"), bad).ok()) << bad.generation << " " << bad.shard;
  }
  EXPECT_TRUE(SegmentBuilder::Create(dir.file("a.seg"), {.generation = std::string(32, 'g')}).ok());
}

TEST(Segment, TrigramsNeverSpanLines) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {{"r", "p", "ab\ncd\nxyz"}});
  EXPECT_EQ(segment->stats().trigram_count, 1u);
  EXPECT_EQ(Ids(*segment, "xyz"), (std::vector<uint32_t>{0}));
}

TEST(Segment, EveryTrigramOfARandomCorpusIsFound) {
  TempDir dir;
  std::mt19937 rng(4);
  std::vector<Doc> docs;
  std::map<uint32_t, std::set<uint32_t>> expected;
  for (uint32_t id = 0; id < 700; ++id) {
    std::string text;
    for (size_t i = 0, n = rng() % 200; i < n; ++i) text.push_back("abcAB\n"[rng() % 6]);
    for (size_t i = 0; i + 2 < text.size(); ++i) {
      if (text.substr(i, 3).find('\n') != std::string::npos) continue;
      expected[Trigram(FoldAscii(text[i]), FoldAscii(text[i + 1]), FoldAscii(text[i + 2]))].insert(id);
    }
    docs.push_back({"r", std::to_string(id), text});
  }
  auto segment = BuildAndOpen(dir, docs);
  EXPECT_EQ(segment->stats().trigram_count, expected.size());
  for (const auto& [trigram, ids] : expected) {
    std::set<uint32_t> got;
    auto cursor = segment->Find(trigram);
    ASSERT_TRUE(cursor.has_value());
    for (; cursor->Valid(); cursor->Next()) got.insert(cursor->Id());
    EXPECT_EQ(got, ids);
  }
}

TEST(Segment, RecordsFilesWithExoticCaseFolds) {
  TempDir dir;
  auto segment = BuildAndOpen(
      dir, {{"r", "a", "plain"}, {"r", "b", "300 \xE2\x84\xAA"}, {"r", "c", "\xC5\xBF"}, {"r", "d", "\xC3\xA9"}});
  ASSERT_EQ(segment->exotic_chunks().size(), 2u);
  EXPECT_EQ(segment->exotic_chunks()[0], 1u);
  EXPECT_EQ(segment->exotic_chunks()[1], 2u);
}

TEST(Segment, ChunksAreWholeLinesAndCoverTheFile) {
  std::string lines;
  for (int i = 0; i < 20000; ++i) lines += "line " + std::to_string(i) + "\n";
  const std::string long_line(3 * kChunkBytes, 'x');
  const std::vector<Doc> docs = {
      {"r", "empty", ""},
      {"r", "lines", lines},
      {"r", "no final newline", lines + "end"},
      {"r", "one long line", long_line},
      {"r", "long line in between", "a\n" + long_line + "\nb\n"},
      {"r", "newlines", std::string(2 * kChunkBytes + 5, '\n')},
      {"r", "exact", std::string(kChunkBytes - 1, 'x') + "\n"},
  };
  TempDir dir;
  auto segment = BuildAndOpen(dir, docs);
  uint32_t id = 0;
  for (uint32_t doc = 0; doc < docs.size(); ++doc) {
    const std::string& content = docs[doc].content;
    uint32_t begin = 0;
    uint32_t line = 1;
    do {
      ASSERT_LT(id, segment->chunk_count());
      const ChunkRecord& c = segment->chunk(id++);
      ASSERT_EQ(c.doc, doc);
      ASSERT_EQ(c.begin, begin);
      ASSERT_EQ(c.first_line, line);
      const std::string text = content.substr(c.begin, c.end - c.begin);
      ASSERT_TRUE(c.end == content.size() || text.back() == '\n');
      ASSERT_TRUE(text.size() <= kChunkBytes || text.find('\n') >= text.size() - 1) << "only a long line is over size";
      line += static_cast<uint32_t>(std::count(text.begin(), text.end(), '\n'));
      begin = c.end;
    } while (begin < content.size());
  }
  EXPECT_EQ(id, segment->chunk_count());
}

TEST(Segment, EmptyCorpus) {
  TempDir dir;
  auto segment = BuildAndOpen(dir, {});
  ASSERT_NE(segment, nullptr);
  EXPECT_EQ(segment->doc_count(), 0u);
  EXPECT_FALSE(segment->Find(Trigram('a', 'b', 'c')).has_value());
}

TEST(Segment, MissingFileIsNotFound) {
  EXPECT_EQ(Segment::Open("/nonexistent/x.seg").status().code(), absl::StatusCode::kNotFound);
}

TEST(Segment, RejectsEveryTruncation) {
  TempDir dir;
  testing::Build(dir.file("a.seg"), {{"r", "p", "hello world"}, {"r", "q", "more \xC5\xBF text"}});
  const std::string bytes = testing::ReadFile(dir.file("a.seg"));
  for (size_t n = 0; n < bytes.size(); ++n) {
    testing::WriteFile(dir.file("cut.seg"), bytes.substr(0, n));
    ASSERT_FALSE(Segment::Open(dir.file("cut.seg")).ok()) << "length " << n;
  }
  testing::WriteFile(dir.file("long.seg"), bytes + "x");
  EXPECT_FALSE(Segment::Open(dir.file("long.seg")).ok());
}

TEST(Segment, RejectsEveryByteFlip) {
  TempDir dir;
  testing::Build(dir.file("a.seg"), {{"r", "p", "hello world"}, {"r", "q", "more \xC5\xBF text"}});
  const std::string bytes = testing::ReadFile(dir.file("a.seg"));
  for (size_t i = 0; i < bytes.size(); ++i) {
    std::string bad = bytes;
    bad[i] = static_cast<char>(bad[i] ^ 0x10);
    testing::WriteFile(dir.file("bad.seg"), bad);
    ASSERT_FALSE(Segment::Open(dir.file("bad.seg")).ok()) << "offset " << i;
  }
}

// Opens a segment whose section `id`, seen as records of type T, was changed and
// given the right checksums, as a buggy builder might write it.
template <typename T>
absl::Status OpenChanged(const std::string& good, SectionId id, const std::function<void(T*)>& change) {
  TempDir dir;
  std::string bytes = good;
  SegmentHeader header;
  std::memcpy(&header, bytes.data(), sizeof(header));
  change(reinterpret_cast<T*>(bytes.data() + header.sections[id].offset));
  testing::FixChecksums(&bytes);
  testing::WriteFile(dir.file("changed.seg"), bytes);
  return Segment::Open(dir.file("changed.seg")).status();
}

std::string BuildBytes(const std::vector<Doc>& docs) {
  TempDir dir;
  testing::Build(dir.file("a.seg"), docs);
  return testing::ReadFile(dir.file("a.seg"));
}

// Text that no chunk covers would be left out of every search without a word.
TEST(Segment, RefusesChunksThatDoNotCoverTheirFiles) {
  const std::string line(kChunkBytes / 2, 'x');
  const std::string good =
      BuildBytes({{"r", "two chunks", line + "\n" + line + "\n"}, {"r", "empty", ""}, {"r", "c", "abc\n"}});
  const auto open_with = [&](const std::function<void(ChunkRecord*)>& change) {
    return OpenChanged<ChunkRecord>(good, kChunks, change);
  };
  EXPECT_TRUE(open_with([](ChunkRecord*) {}).ok());
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[0].begin = 1; }).ok()) << "the start of a file is missing";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[0].end -= 1; }).ok()) << "a gap between two chunks";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[1].begin -= 1; }).ok()) << "two chunks overlap";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[1].end -= 1; }).ok()) << "the end of a file is missing";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[2].doc = 0; }).ok()) << "a file without a chunk";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[3].doc = 3; }).ok()) << "a file that does not exist";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[0].first_line = 0; }).ok()) << "lines count from 1";
  EXPECT_FALSE(open_with([](ChunkRecord* c) { c[1].first_line = 1; }).ok()) << "a line number twice";
  for (const int shift : {-1, 1}) {
    EXPECT_FALSE(open_with([&](ChunkRecord* c) { c[1].begin = c[0].end += shift; }).ok()) << "a line cut in two";
  }
}

// Chunks that a posting list leaves out would be left out of searches, too.
TEST(Segment, RefusesPostingListsThatDoNotDecode) {
  // The only list is that of "abc": two entries {last id, end} in the skip table,
  // two blocks that are just a width of 0, and 44 gaps of 0.
  const std::string good = BuildBytes(std::vector<Doc>(300, {"r", "p", "abc\n"}));
  const auto change_list = [&](const std::function<void(char*)>& change) {
    return OpenChanged<char>(good, kPostings, change);
  };
  const auto change_skips = [&](const std::function<void(uint32_t*)>& change) {
    return OpenChanged<uint32_t>(good, kPostings, change);
  };
  const auto change_count = [&](int by) {
    return OpenChanged<uint32_t>(good, kCounts, [&](uint32_t* counts) { counts[0] += by; });
  };
  EXPECT_TRUE(change_list([](char*) {}).ok());
  EXPECT_FALSE(change_list([](char* list) { list[17] = 33; }).ok()) << "an impossible width";
  EXPECT_FALSE(change_list([](char* list) { list[17] = 1; }).ok()) << "a block of another length";
  EXPECT_FALSE(change_list([](char* list) { list[61] = 1; }).ok()) << "a chunk that does not exist";
  EXPECT_FALSE(change_list([](char* list) { list[61] = '\x80'; }).ok()) << "a gap without an end";
  EXPECT_FALSE(change_skips([](uint32_t* skips) { skips[0] -= 1; }).ok()) << "a wrong last id";
  EXPECT_FALSE(change_skips([](uint32_t* skips) { skips[2] += 1; }).ok()) << "a wrong last id";
  EXPECT_FALSE(change_count(-1).ok()) << "something after the last id";
  EXPECT_FALSE(change_count(1).ok()) << "an id is missing";
  EXPECT_FALSE(change_count(-300).ok()) << "no ids at all";
}

TEST(SegmentBuilder, AbandonedBuildLeavesNothingBehind) {
  TempDir dir;
  {
    auto builder = SegmentBuilder::Create(dir.file("a.seg"));
    ASSERT_TRUE(builder.ok());
    ASSERT_TRUE((*builder)->Add("r", "p", "content").ok());
  }
  EXPECT_TRUE(std::filesystem::is_empty(std::filesystem::path(dir.file("a.seg")).parent_path()));
}

}  // namespace
}  // namespace trawl
