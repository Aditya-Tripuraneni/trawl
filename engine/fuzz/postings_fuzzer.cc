// Checks the posting list cursor in two ways: lists that were encoded properly
// must behave like the sorted ids they came from, and arbitrary bytes must
// neither be read past their end nor yield more ids than were announced.

#include <fuzzer/FuzzedDataProvider.h>

#include <algorithm>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <memory>
#include <string>
#include <vector>

#include "core/postings.h"

namespace {

void Require(bool condition, const char* what) {
  if (condition) return;
  std::fprintf(stderr, "WRONG: %s\n", what);
  std::abort();
}

// A copy with nothing after it, so that the address sanitizer notices reads
// past the end.
class ExactCopy {
 public:
  explicit ExactCopy(const std::string& bytes) : size_(bytes.size()), data_(new char[bytes.size()]) {
    std::copy(bytes.begin(), bytes.end(), data_.get());
  }
  std::string_view view() const { return {data_.get(), size_}; }

 private:
  size_t size_;
  std::unique_ptr<char[]> data_;
};

void CheckRoundTrip(FuzzedDataProvider& input) {
  // Mostly small gaps, with runs of consecutive ids and the odd leap, so that
  // blocks of every width come up.
  std::vector<uint32_t> ids;
  uint64_t next = input.ConsumeBool() ? 0 : input.ConsumeIntegral<uint32_t>();
  const int max_shift = input.ConsumeIntegralInRange<int>(0, 31);
  const size_t operations = input.ConsumeIntegralInRange<size_t>(0, 64);
  std::vector<uint64_t> seeks;
  for (size_t i = 0; i < operations; ++i) seeks.push_back(input.ConsumeIntegral<uint32_t>());
  while (input.remaining_bytes() > 0 && ids.size() < 5000 && next <= UINT32_MAX) {
    const uint8_t b = input.ConsumeIntegral<uint8_t>();
    const size_t run = b < 16 ? size_t{b} * 16 + 1 : 1;
    for (size_t i = 0; i < run && next <= UINT32_MAX; ++i) ids.push_back(static_cast<uint32_t>(next++));
    if (b >= 16) next += uint64_t{b} << (b % (max_shift + 1)) >> 4;
  }

  std::string encoded;
  trawl::EncodePostings(ids, &encoded);
  const ExactCopy copy(encoded);
  const auto count = static_cast<uint32_t>(ids.size());

  trawl::PostingCursor all(copy.view(), count);
  for (const uint32_t id : ids) {
    Require(all.Valid() && all.Id() == id, "Next() skips or changes an id");
    all.Next();
  }
  Require(!all.Valid(), "ids after the last one");

  // Each operation is a step or a seek; the plain list says where it must lead.
  trawl::PostingCursor cursor(copy.view(), count);
  size_t at = 0;
  for (const uint64_t s : seeks) {
    if (s % 4 == 0) {
      if (at == ids.size()) break;
      cursor.Next();
      ++at;
    } else {
      // Near an id that is still ahead, or anywhere.
      uint32_t target = static_cast<uint32_t>(s);
      if (s % 4 != 1 && at < ids.size())
        target = ids[at + (s >> 4) % (ids.size() - at)] + static_cast<uint32_t>(s >> 2) % 3 - 1;
      cursor.Seek(target);
      at = std::max<size_t>(at, static_cast<size_t>(std::lower_bound(ids.begin(), ids.end(), target) - ids.begin()));
    }
    Require(cursor.Valid() == (at < ids.size()), "the cursor ends at the wrong place");
    if (at < ids.size()) Require(cursor.Id() == ids[at], "the cursor stops at the wrong id");
  }
}

void CheckGarbage(FuzzedDataProvider& input) {
  const uint32_t count =
      input.ConsumeBool() ? input.ConsumeIntegralInRange<uint32_t>(0, 1000) : input.ConsumeIntegral<uint32_t>();
  const size_t operations = input.ConsumeIntegralInRange<size_t>(0, 32);
  std::vector<uint32_t> seeks;
  for (size_t i = 0; i < operations; ++i) seeks.push_back(input.ConsumeIntegral<uint32_t>());
  const ExactCopy copy(input.ConsumeRemainingBytesAsString());

  uint64_t seen = 0;
  for (trawl::PostingCursor cursor(copy.view(), count); cursor.Valid(); cursor.Next()) ++seen;
  Require(seen <= count, "more ids than the list has");
  if (trawl::PostingCursor::IsValidList(copy.view(), count, UINT32_MAX)) {
    Require(seen == count, "a valid list loses ids");
  }

  trawl::PostingCursor cursor(copy.view(), count);
  for (const uint32_t target : seeks) {
    if (target % 3 == 0 && cursor.Valid()) cursor.Next();
    cursor.Seek(target);
    if (cursor.Valid()) Require(cursor.Id() >= target || target < cursor.Id(), "Seek() stops too early");
  }
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
  FuzzedDataProvider input(data, size);
  if (input.ConsumeBool()) {
    CheckRoundTrip(input);
  } else {
    CheckGarbage(input);
  }
  return 0;
}
