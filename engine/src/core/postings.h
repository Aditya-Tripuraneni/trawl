// Compressed lists of ids, which are those of chunks (see segment.h).
//
// A list is stored as
//
//   skip table   one {last id, end offset} pair per full block of 128 ids
//   blocks       one width byte, then 128 bit-packed gaps
//   tail         the remaining 0..127 gaps as varints
//
// A gap is (id - previous id - 1), so a run of consecutive ids packs to zero
// bits. The skip table lets Seek() jump over whole blocks without decoding
// them, which is what makes intersecting a short list with a long one cheap.
#pragma once

#include <array>
#include <cstddef>
#include <cstdint>
#include <optional>
#include <span>
#include <string>
#include <string_view>

namespace trawl {

inline constexpr uint32_t kPostingBlock = 128;

// Appends the encoding of `ids`, which must be strictly increasing.
void EncodePostings(std::span<const uint32_t> ids, std::string* out);

// Walks an encoded list. Never reads outside `data`: a malformed list ends
// early instead.
class PostingCursor {
 public:
  PostingCursor(std::string_view data, uint32_t count);

  // Whether a cursor would find `count` increasing ids below `limit`, with
  // Next() and with Seek(), and nothing is left over. An empty list, which
  // nobody writes, does not count as valid.
  static bool IsValidList(std::string_view data, uint32_t count, uint32_t limit);

  bool Valid() const { return pos_ < block_len_; }
  uint32_t Id() const { return buffer_[pos_]; }
  uint32_t count() const { return count_; }

  void Next() {
    if (++pos_ >= block_len_) LoadBlock(block_ + 1);
  }

  // Moves to the first id >= target. Never moves backwards.
  void Seek(uint32_t target);

 private:
  struct Skip {
    uint32_t last;
    uint32_t end;
  };

  // A full block's gaps, of `width` bits each.
  struct Block {
    uint32_t next;  // the smallest id that could be its first
    uint32_t width;
    const char* gaps;
  };

  Skip SkipAt(uint32_t block) const;
  std::optional<Block> BlockAt(uint32_t block) const;  // nullopt if it is malformed
  template <typename F>
  void ForEachGap(const Block& block, F use) const;
  void LoadBlock(uint32_t block);
  bool LoadTail();  // returns whether it is complete and the last thing in the data
  void Stop() {
    pos_ = block_len_ = 0;
    block_ = full_blocks_ + 1;
  }

  const char* skips_ = nullptr;
  std::string_view data_;
  uint32_t count_ = 0;
  uint32_t full_blocks_ = 0;
  uint32_t block_ = 0;  // full_blocks_ means the tail
  uint32_t pos_ = 0;
  uint32_t block_len_ = 0;
  std::array<uint32_t, kPostingBlock> buffer_;
};

}  // namespace trawl
