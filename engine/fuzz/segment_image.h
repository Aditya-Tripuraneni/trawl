// Segment files made in memory, for fuzzing.
//
// Written from the description in core/segment.h rather than by calling
// SegmentBuilder: the builder spends 20 ms going through all possible trigrams,
// which would leave a fuzzer some 50 tries a second, and a second writer also
// checks the first one's reading of the format.
#pragma once

#include <cstddef>
#include <cstdint>
#include <memory>
#include <string>
#include <vector>

#include "absl/status/statusor.h"
#include "core/segment.h"

namespace trawl::fuzzing {

// A valid segment holding `files`, with a new chunk after every
// `lines_per_chunk` lines.
std::string MakeImage(const std::vector<std::string>& files, size_t lines_per_chunk);

// Makes the header of a damaged image consistent again: section offsets, sizes,
// counts and checksums. What is inside the sections stays as it is, so that
// the checks behind the checksums get exercised. `image` must be at least
// sizeof(SegmentHeader) long.
void RepairHeader(uint8_t* image, size_t size);

// Goes through a temporary file, as Segment opens nothing else.
absl::StatusOr<std::shared_ptr<const Segment>> OpenImage(const void* image, size_t size);

}  // namespace trawl::fuzzing
