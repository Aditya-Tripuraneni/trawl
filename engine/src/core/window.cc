#include "core/window.h"

#include <algorithm>
#include <limits>
#include <utility>

#include "core/byte_frequency.h"
#include "core/simd.h"

namespace trawl {
namespace {

// Which positions to look at: rare ones first, and far apart, since
// neighbouring bytes of text tend to belong to the same sets.
std::vector<size_t> ChooseOffsets(const Window& window, size_t count) {
  std::vector<size_t> chosen;
  while (chosen.size() < std::min(count, window.size())) {
    size_t best = 0;
    double best_cost = std::numeric_limits<double>::infinity();
    for (size_t i = 0; i < window.size(); ++i) {
      if (std::find(chosen.begin(), chosen.end(), i) != chosen.end()) continue;
      size_t distance = window.size();
      for (size_t c : chosen) distance = std::min(distance, i > c ? i - c : c - i);
      const double cost = window[i].Frequency() * (1 + 4.0 / static_cast<double>(distance));
      if (cost < best_cost) {
        best = i;
        best_cost = cost;
      }
    }
    chosen.push_back(best);
  }
  return chosen;
}

#ifdef TRAWL_SIMD
struct LoadedProbe {
  size_t offset;
  bool inverted;
  Simd::Vector low;
  Simd::Vector high;

  // Which of the places from `p` on have a byte that the probe accepts.
  TRAWL_SIMD uint64_t Hits(const char* p) const {
    const Simd::Vector found = Simd::LookUp(low, high, Simd::Load(p + offset));
    return Simd::NonZero(inverted ? Simd::IsZero(found) : found);
  }
};

// Finds the first place from `at` on where every probe accepts its byte and
// `matches` agrees. Each place has `window` bytes of text.
template <size_t kMaxProbes, typename Probe, typename Matches>
TRAWL_SIMD Progress FindWithProbes(std::string_view text, size_t at, size_t window, const std::vector<Probe>& probes,
                                   Matches matches) {
  LoadedProbe loaded[kMaxProbes];
  const size_t count = probes.size();
  for (size_t k = 0; k < count; ++k) {
    loaded[k].offset = probes[k].offset;
    loaded[k].inverted = probes[k].inverted;
    loaded[k].low = Simd::LoadTable(probes[k].low.data());
    loaded[k].high = Simd::LoadTable(probes[k].high.data());
  }
  // In a window of one byte, the only probe counts twice.
  const LoadedProbe& first = loaded[0];
  const LoadedProbe& second = loaded[count > 1 ? 1 : 0];
  for (; at + Simd::kWidth + window - 1 <= text.size(); at += Simd::kWidth) {
    const char* const p = text.data() + at;
    // Many a set alone has a hit in about every other vector, which is the
    // worst case for predicting a branch. Hits of two at once are rarer.
    uint64_t hits = first.Hits(p) & second.Hits(p);
    for (size_t k = 2; k < count && hits != 0; ++k) hits &= loaded[k].Hits(p);
    while (hits != 0) {
      const size_t place = at + TakeFirst(&hits);
      if (matches(place)) return {.found = true, .at = place};
    }
  }
  return {.found = false, .at = at};
}
#endif

}  // namespace

ByteSet ByteSet::Of(unsigned char c) {
  ByteSet s;
  s.Add(c);
  return s;
}

ByteSet ByteSet::Any() {
  ByteSet s = Of('\n');
  s.Invert();
  return s;
}

void ByteSet::Add(unsigned char c) {
  if (c < 0x80) {
    ascii_[c / 64] |= uint64_t{1} << (c % 64);
  } else {
    non_ascii_ = true;
  }
}

void ByteSet::AddRange(unsigned char first, unsigned char last) {
  for (unsigned c = first; c <= last; ++c) Add(static_cast<unsigned char>(c));
}

void ByteSet::Remove(unsigned char c) {
  if (c < 0x80) ascii_[c / 64] &= ~(uint64_t{1} << (c % 64));
}

void ByteSet::Merge(const ByteSet& other) {
  ascii_[0] |= other.ascii_[0];
  ascii_[1] |= other.ascii_[1];
  non_ascii_ |= other.non_ascii_;
}

void ByteSet::Invert() {
  ascii_[0] = ~ascii_[0];
  ascii_[1] = ~ascii_[1];
  non_ascii_ = !non_ascii_;
}

void ByteSet::FoldCase() {
  for (unsigned char c = 'a'; c <= 'z'; ++c) {
    const auto upper = static_cast<unsigned char>(c - 0x20);
    if (Contains(c) || Contains(upper)) {
      Add(c);
      Add(upper);
    }
  }
}

double ByteSet::Frequency() const {
  int total = 0;
  for (size_t c = 0; c < kByteFrequency.size(); ++c) {
    if (Contains(static_cast<unsigned char>(c))) total += kByteFrequency[c];
  }
  return std::min(1.0, total / 100000.0);
}

double Frequency(const Window& window) {
  double f = 1;
  for (const ByteSet& set : window) f *= set.Frequency();
  return f;
}

WindowFinder::WindowFinder(Window window) : window_(std::move(window)) {
  for (size_t offset : ChooseOffsets(window_, kProbes)) probes_.push_back(MakeProbe(offset, window_[offset]));
}

WindowFinder::Probe WindowFinder::MakeProbe(size_t offset, ByteSet set) {
  Probe probe{.offset = offset, .inverted = set.has_non_ascii(), .low = {}, .high = {}};
  if (probe.inverted) set.Invert();
  for (unsigned c = 0; c < 0x80; ++c) {
    if (!set.Contains(static_cast<unsigned char>(c))) continue;
    // Row c / 16 of the ASCII table gets bit c / 16.
    const auto row = static_cast<uint8_t>(1u << (c >> 4));
    for (size_t lane : {0, 16}) {
      probe.low[lane + (c & 0x0F)] |= row;
      probe.high[lane + (c >> 4)] |= row;
    }
  }
  return probe;
}

bool WindowFinder::MatchesAt(const char* p) const {
  for (size_t i = 0; i < window_.size(); ++i) {
    if (!window_[i].Contains(static_cast<unsigned char>(p[i]))) return false;
  }
  return true;
}

size_t WindowFinder::FindScalar(std::string_view haystack, size_t from) const {
  for (size_t i = from; i + window_.size() <= haystack.size(); ++i) {
    if (MatchesAt(haystack.data() + i)) return i;
  }
  return npos;
}

size_t WindowFinder::Find(std::string_view haystack, size_t from) const {
#ifdef TRAWL_SIMD
  if (HasSimd()) {
    const auto matches = [&](size_t at) { return MatchesAt(haystack.data() + at); };
    const Progress progress = FindWithProbes<kProbes>(haystack, from, window_.size(), probes_, matches);
    if (progress.found) return progress.at;
    from = progress.at;
  }
#endif
  return FindScalar(haystack, from);
}

}  // namespace trawl
