#include "core/postings.h"

#include <algorithm>
#include <random>
#include <set>
#include <vector>

#include "gtest/gtest.h"

namespace trawl {
namespace {

std::vector<uint32_t> RandomIds(size_t n, uint32_t max_gap, std::mt19937& rng) {
  std::vector<uint32_t> ids;
  uint32_t next = rng() % max_gap;
  for (size_t i = 0; i < n; ++i) {
    ids.push_back(next);
    next += 1 + rng() % max_gap;
  }
  return ids;
}

std::vector<uint32_t> ReadAll(PostingCursor c) {
  std::vector<uint32_t> out;
  for (; c.Valid(); c.Next()) out.push_back(c.Doc());
  return out;
}

TEST(Postings, RoundTripsRandomLists) {
  std::mt19937 rng(1);
  for (size_t n : {0, 1, 127, 128, 129, 256, 10000}) {
    for (uint32_t gap : {1, 2, 100, 300000}) {
      const auto ids = RandomIds(n, gap, rng);
      std::string data;
      EncodePostings(ids, &data);
      EXPECT_EQ(ReadAll(PostingCursor(data, static_cast<uint32_t>(n))), ids) << n << " gap " << gap;
    }
  }
}

TEST(Postings, HandlesTheLargestIds) {
  std::vector<uint32_t> ids = {0, 0xFFFFFFFEu, 0xFFFFFFFFu};
  std::string data;
  EncodePostings(ids, &data);
  EXPECT_EQ(ReadAll(PostingCursor(data, 3)), ids);

  ids.clear();
  for (uint32_t i = 0; i < 128; ++i) ids.push_back(i == 0 ? 0 : 0xFFFFFFFFu - 127 + i);
  data.clear();
  EncodePostings(ids, &data);
  EXPECT_EQ(ReadAll(PostingCursor(data, 128)), ids);
}

TEST(Postings, ConsecutiveIdsTakeAlmostNoSpace) {
  std::vector<uint32_t> ids(1280);
  for (uint32_t i = 0; i < ids.size(); ++i) ids[i] = i;
  std::string data;
  EncodePostings(ids, &data);
  EXPECT_EQ(data.size(), 10u * (8 + 1));
}

TEST(Postings, SeekMatchesLowerBound) {
  std::mt19937 rng(2);
  for (int round = 0; round < 300; ++round) {
    const size_t n = rng() % 1000;
    const auto ids = RandomIds(n, 1 + rng() % 50, rng);
    std::string data;
    EncodePostings(ids, &data);
    PostingCursor cursor(data, static_cast<uint32_t>(n));
    uint32_t target = 0;
    auto expected = ids.begin();
    while (true) {
      target += rng() % 700;
      cursor.Seek(target);
      expected = std::lower_bound(expected, ids.end(), target);
      ASSERT_EQ(cursor.Valid(), expected != ids.end());
      if (!cursor.Valid()) break;
      ASSERT_EQ(cursor.Doc(), *expected);
      if (rng() % 2) {
        cursor.Next();
        ++expected;
        ASSERT_EQ(cursor.Valid(), expected != ids.end());
        if (!cursor.Valid()) break;
        ASSERT_EQ(cursor.Doc(), *expected);
      }
    }
  }
}

TEST(Postings, MalformedDataNeverReadsOutOfBounds) {
  std::mt19937 rng(3);
  for (int round = 0; round < 5000; ++round) {
    // A heap copy of the exact size lets AddressSanitizer see any overrun.
    std::vector<char> data(rng() % 300);
    for (char& c : data) c = static_cast<char>(rng() % 4 ? rng() % 8 : rng());
    PostingCursor c(std::string_view(data.data(), data.size()), rng() % 600);
    for (int steps = 0; c.Valid() && steps < 1000; ++steps) {
      if (rng() % 3 == 0) {
        c.Seek(c.Doc() + rng() % 100);
      } else {
        c.Next();
      }
    }
  }
}

}  // namespace
}  // namespace trawl
