#include "core/postings.h"

#include <algorithm>
#include <functional>
#include <random>
#include <set>
#include <vector>

#include "gtest/gtest.h"

namespace trawl {
namespace {

// The generator's own type has 64 bits on some systems.
uint32_t Below(uint32_t limit, std::mt19937& rng) { return static_cast<uint32_t>(rng() % limit); }

std::vector<uint32_t> RandomIds(size_t n, uint32_t max_gap, std::mt19937& rng) {
  std::vector<uint32_t> ids;
  uint32_t next = Below(max_gap, rng);
  for (size_t i = 0; i < n; ++i) {
    ids.push_back(next);
    next += 1 + Below(max_gap, rng);
  }
  return ids;
}

std::vector<uint32_t> ReadAll(PostingCursor c) {
  std::vector<uint32_t> out;
  for (; c.Valid(); c.Next()) out.push_back(c.Id());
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
    const uint32_t n = Below(1000, rng);
    const auto ids = RandomIds(n, 1 + Below(50, rng), rng);
    std::string data;
    EncodePostings(ids, &data);
    PostingCursor cursor(data, n);
    uint32_t target = 0;
    auto expected = ids.begin();
    while (true) {
      target += Below(700, rng);
      cursor.Seek(target);
      expected = std::lower_bound(expected, ids.end(), target);
      ASSERT_EQ(cursor.Valid(), expected != ids.end());
      if (!cursor.Valid()) break;
      ASSERT_EQ(cursor.Id(), *expected);
      if (Below(2, rng) == 1) {
        cursor.Next();
        ++expected;
        ASSERT_EQ(cursor.Valid(), expected != ids.end());
        if (!cursor.Valid()) break;
        ASSERT_EQ(cursor.Id(), *expected);
      }
    }
  }
}

TEST(Postings, KnowsAValidList) {
  std::mt19937 rng(4);
  for (const uint32_t n : {1, 127, 128, 129, 256, 1000}) {
    for (const uint32_t gap : {1, 2, 100, 300000}) {
      const auto ids = RandomIds(n, gap, rng);
      std::string data;
      EncodePostings(ids, &data);
      EXPECT_TRUE(PostingCursor::IsValidList(data, n, ids.back() + 1));
      EXPECT_FALSE(PostingCursor::IsValidList(data, n, ids.back())) << "an id at the limit";
      EXPECT_FALSE(PostingCursor::IsValidList(data, n - 1, ids.back() + 1));
      EXPECT_FALSE(PostingCursor::IsValidList(data, n + 1, ids.back() + 1));
      EXPECT_FALSE(PostingCursor::IsValidList(data + '\0', n, ids.back() + 1));
      EXPECT_FALSE(PostingCursor::IsValidList(data.substr(0, data.size() - 1), n, ids.back() + 1));
    }
  }
}

// Whatever is wrong with a list that counts as valid, no id gets lost.
TEST(Postings, FindsEveryIdOfAListThatCountsAsValid) {
  std::mt19937 rng(5);
  int valid = 0;
  for (int round = 0; round < 20000; ++round) {
    const uint32_t n = 1 + Below(600, rng);
    auto ids = RandomIds(n, 1 + Below(300, rng), rng);
    const uint32_t limit = ids.back() + 1 + Below(300, rng);
    std::string data;
    EncodePostings(ids, &data);
    data[rng() % data.size()] ^= static_cast<char>(1 << Below(8, rng));
    if (!PostingCursor::IsValidList(data, n, limit)) continue;
    ++valid;
    ids = ReadAll(PostingCursor(data, n));
    ASSERT_EQ(ids.size(), n);
    ASSERT_EQ(std::adjacent_find(ids.begin(), ids.end(), std::greater_equal<>()), ids.end());
    ASSERT_LT(ids.back(), limit);
    for (const uint32_t id : ids) {
      PostingCursor cursor(data, n);
      cursor.Seek(id);
      ASSERT_TRUE(cursor.Valid());
      ASSERT_EQ(cursor.Id(), id);
    }
  }
  EXPECT_GT(valid, 1000);
}

TEST(Postings, MalformedDataNeverReadsOutOfBounds) {
  std::mt19937 rng(3);
  for (int round = 0; round < 5000; ++round) {
    // A heap copy of the exact size lets AddressSanitizer see any overrun.
    std::vector<char> data(Below(300, rng));
    for (char& c : data) c = static_cast<char>(Below(4, rng) > 0 ? Below(8, rng) : Below(256, rng));
    PostingCursor c(std::string_view(data.data(), data.size()), Below(600, rng));
    for (int steps = 0; c.Valid() && steps < 1000; ++steps) {
      if (Below(3, rng) == 0) {
        c.Seek(c.Id() + Below(100, rng));
      } else {
        c.Next();
      }
    }
  }
}

}  // namespace
}  // namespace trawl
