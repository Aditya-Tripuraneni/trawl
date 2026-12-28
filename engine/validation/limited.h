// Checks that a search with small limits, shared out over several threads,
// gives the beginning of the answer to the same search without either.
#pragma once

#include <optional>

#include "check.h"
#include "core/searcher.h"
#include "core/segment.h"

namespace trawl::validation {

// `full` is the answer to `options`, which must not limit it. If that left out
// lines too long for the pattern, this has to leave out the same.
std::optional<Disagreement> CompareLimited(const Segment& segment, SearchOptions options, const SearchResult& full);

}  // namespace trawl::validation
