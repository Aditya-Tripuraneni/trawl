#include "core/segment.h"

#include <cstring>
#include <map>
#include <random>
#include <set>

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
  for (; cursor->Valid(); cursor->Next()) out.push_back(cursor->Doc());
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
    for (; cursor->Valid(); cursor->Next()) got.insert(cursor->Doc());
    EXPECT_EQ(got, ids);
  }
}

TEST(Segment, RecordsFilesWithExoticCaseFolds) {
  TempDir dir;
  auto segment = BuildAndOpen(
      dir, {{"r", "a", "plain"}, {"r", "b", "300 \xE2\x84\xAA"}, {"r", "c", "\xC5\xBF"}, {"r", "d", "\xC3\xA9"}});
  ASSERT_EQ(segment->exotic_docs().size(), 2u);
  EXPECT_EQ(segment->exotic_docs()[0], 1u);
  EXPECT_EQ(segment->exotic_docs()[1], 2u);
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
