// Makes long lines that match a pattern in one place only.
//
// The engine searches a line that is too long for the pattern in overlapping
// pieces. A match is easiest to lose, or to imagine, where one of them begins
// or ends, and in ordinary text there is hardly ever one just there.
#pragma once

#include <string>
#include <vector>

#include "check.h"
#include "corpus.h"

namespace trawl::validation {

// One line per document, most of them of 60 to 256 KiB. The match comes from the
// first of `texts` that has one, and the path of each document says where it is.
// There is always a document, though without a match if no text has one, so that
// no pattern goes uncounted.
std::vector<Document> LongLinesFor(const Query& query, const std::vector<std::string>& texts);

}  // namespace trawl::validation
