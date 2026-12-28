#include "core/postings.h"

#include <algorithm>
#include <bit>
#include <cstring>

namespace trawl {
namespace {

constexpr size_t kSkipBytes = 8;  // {uint32 last id, uint32 end offset}

uint64_t Load64(const char* p) {
  uint64_t v;
  std::memcpy(&v, p, sizeof(v));
  return v;
}

void AppendU32(uint32_t v, std::string* out) { out->append(reinterpret_cast<const char*>(&v), sizeof(v)); }

constexpr size_t PackedBytes(uint32_t width) { return size_t{kPostingBlock} * width / 8; }

void AppendPacked(std::span<const uint32_t> gaps, uint32_t width, std::string* out) {
  uint64_t pending = 0;
  uint32_t bits = 0;
  for (uint32_t gap : gaps) {
    pending |= uint64_t{gap} << bits;
    bits += width;
    while (bits >= 8) {
      out->push_back(static_cast<char>(pending & 0xFF));
      pending >>= 8;
      bits -= 8;
    }
  }
}

void AppendVarint(uint32_t v, std::string* out) {
  while (v >= 0x80) {
    out->push_back(static_cast<char>(v | 0x80));
    v >>= 7;
  }
  out->push_back(static_cast<char>(v));
}

}  // namespace

void EncodePostings(std::span<const uint32_t> ids, std::string* out) {
  const size_t full_blocks = ids.size() / kPostingBlock;
  std::string blocks;
  std::array<uint32_t, kPostingBlock> gaps;
  uint32_t next = 0;  // the smallest id that could come next
  for (size_t b = 0; b < full_blocks; ++b) {
    const auto block = ids.subspan(b * kPostingBlock, kPostingBlock);
    uint32_t all_bits = 0;
    for (uint32_t i = 0; i < kPostingBlock; ++i) {
      gaps[i] = block[i] - next;
      all_bits |= gaps[i];
      next = block[i] + 1;
    }
    const auto width = static_cast<uint32_t>(std::bit_width(all_bits));
    blocks.push_back(static_cast<char>(width));
    AppendPacked(gaps, width, &blocks);
    AppendU32(block.back(), out);
    AppendU32(static_cast<uint32_t>(blocks.size()), out);
  }
  out->append(blocks);
  for (uint32_t id : ids.subspan(full_blocks * kPostingBlock)) {
    AppendVarint(id - next, out);
    next = id + 1;
  }
}

PostingCursor::PostingCursor(std::string_view data, uint32_t count)
    : count_(count), full_blocks_(count / kPostingBlock) {
  const size_t skip_bytes = size_t{full_blocks_} * kSkipBytes;
  if (count == 0 || data.size() < skip_bytes) return;
  skips_ = data.data();
  data_ = data.substr(skip_bytes);
  LoadBlock(0);
}

PostingCursor::Skip PostingCursor::SkipAt(uint32_t block) const {
  Skip s;
  std::memcpy(&s, skips_ + size_t{block} * kSkipBytes, sizeof(s));
  return s;
}

std::optional<PostingCursor::Block> PostingCursor::BlockAt(uint32_t block) const {
  // The first id of a list is stored as a gap from "-1", hence the wraparound.
  const Skip prev = block == 0 ? Skip{UINT32_MAX, 0} : SkipAt(block - 1);
  const Skip skip = SkipAt(block);
  if (prev.end >= data_.size() || skip.end > data_.size()) return std::nullopt;
  const char* const p = data_.data() + prev.end;
  const uint32_t width = static_cast<unsigned char>(*p);
  if (width > 32 || prev.end + 1 + PackedBytes(width) != skip.end) return std::nullopt;
  return Block{.next = prev.last + 1, .width = width, .gaps = p + 1};
}

template <typename F>
void PostingCursor::ForEachGap(const Block& block, F use) const {
  const char* p = block.gaps;
  std::array<char, PackedBytes(32) + sizeof(uint64_t)> padded;
  if (data_.data() + data_.size() - p < static_cast<ptrdiff_t>(PackedBytes(block.width) + sizeof(uint64_t))) {
    // Too close to the end for 8-byte loads: work on a padded copy.
    padded.fill(0);
    std::memcpy(padded.data(), p, PackedBytes(block.width));
    p = padded.data();
  }
  const uint64_t mask = (uint64_t{1} << block.width) - 1;
  for (uint32_t i = 0, bit = 0; i < kPostingBlock; ++i, bit += block.width) {
    use(static_cast<uint32_t>((Load64(p + bit / 8) >> (bit % 8)) & mask));
  }
}

bool PostingCursor::IsValidList(std::string_view data, uint32_t count, uint32_t limit) {
  PostingCursor cursor(data, count);
  if (cursor.skips_ == nullptr) return false;
  // Ids have 32 bits and wrap around. The sums here do not, so they are right
  // only if the ids increase.
  uint64_t next = 0;
  for (uint32_t i = 0; i < cursor.full_blocks_; ++i) {
    const auto block = cursor.BlockAt(i);
    if (!block) return false;
    uint64_t gaps = 0;
    cursor.ForEachGap(*block, [&](uint32_t gap) { gaps += gap; });
    next += gaps + kPostingBlock;
    if (next != uint64_t{cursor.SkipAt(i).last} + 1) return false;
  }
  if (!cursor.LoadTail()) return false;
  for (; cursor.pos_ < cursor.block_len_; ++cursor.pos_) {
    if (cursor.Id() < next) return false;
    next = uint64_t{cursor.Id()} + 1;
  }
  return next <= limit;
}

void PostingCursor::LoadBlock(uint32_t block) {
  block_ = block;
  if (block == full_blocks_) {
    LoadTail();
    return;
  }
  if (block > full_blocks_) return Stop();
  const auto b = BlockAt(block);
  if (!b) return Stop();
  uint32_t next = b->next;
  uint32_t* id = buffer_.data();
  ForEachGap(*b, [&](uint32_t gap) {
    next += gap;
    *id++ = next++;
  });
  pos_ = 0;
  block_len_ = kPostingBlock;
}

bool PostingCursor::LoadTail() {
  const Skip prev = full_blocks_ == 0 ? Skip{UINT32_MAX, 0} : SkipAt(full_blocks_ - 1);
  const uint32_t want = count_ % kPostingBlock;
  if (prev.end > data_.size()) {
    Stop();
    return false;
  }
  const char* p = data_.data() + prev.end;
  const char* const end = data_.data() + data_.size();
  uint32_t next = prev.last + 1;
  uint32_t n = 0;
  for (; n < want; ++n) {
    uint32_t gap = 0;
    uint32_t shift = 0;
    bool done = false;
    while (p != end && shift < 35) {
      const auto byte = static_cast<unsigned char>(*p++);
      gap |= static_cast<uint32_t>(uint64_t{byte & 0x7Fu} << shift);
      shift += 7;
      if ((byte & 0x80) == 0) {
        done = true;
        break;
      }
    }
    if (!done) break;
    next += gap;
    buffer_[n] = next++;
  }
  pos_ = 0;
  block_len_ = n;
  return n == want && p == end;
}

void PostingCursor::Seek(uint32_t target) {
  if (!Valid() || Id() >= target) return;
  if (buffer_[block_len_ - 1] < target) {
    // Find the first later block whose last id reaches the target. Gallop
    // first: consecutive seeks usually land close by.
    uint32_t lo = block_ + 1;
    uint32_t step = 1;
    uint32_t hi = lo;
    while (hi < full_blocks_ && SkipAt(hi).last < target) {
      lo = hi + 1;
      hi += step;
      step *= 2;
    }
    hi = std::min(hi, full_blocks_);
    while (lo < hi) {
      const uint32_t mid = lo + (hi - lo) / 2;
      if (SkipAt(mid).last < target) {
        lo = mid + 1;
      } else {
        hi = mid;
      }
    }
    LoadBlock(lo);
    if (!Valid()) return;
  }
  const auto begin = buffer_.begin() + pos_;
  const auto it = std::lower_bound(begin, buffer_.begin() + block_len_, target);
  pos_ = static_cast<uint32_t>(it - buffer_.begin());
  // Only the tail can end below the target, and nothing follows the tail.
  if (pos_ == block_len_) Stop();
}

}  // namespace trawl
