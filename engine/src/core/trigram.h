#pragma once

#include <cstdint>

namespace trawl {

inline constexpr unsigned char FoldAscii(unsigned char c) {
  return (c >= 'A' && c <= 'Z') ? static_cast<unsigned char>(c | 0x20) : c;
}

inline constexpr uint32_t Trigram(unsigned char a, unsigned char b, unsigned char c) {
  return (uint32_t{a} << 16) | (uint32_t{b} << 8) | uint32_t{c};
}

}  // namespace trawl
