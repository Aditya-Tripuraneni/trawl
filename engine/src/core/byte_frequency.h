#pragma once

#include <array>

namespace trawl {

// How often each byte occurs in source code, per 100,000 bytes. The average of
// samples of 3,000 files each from 20 repositories: those that bench/corpora.tsv
// uses for "huge" only, so that the table is not made for the kernel's text.
// Used to look for the rare parts of a pattern first, so it affects speed but
// never results.
inline constexpr std::array<int, 256> kByteFrequency = {
    // clang-format off
    1, 1, 1, 1, 1, 1, 1, 1, 1, 271, 2547, 1, 1, 6, 1, 1,
    1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
    19222, 52, 1164, 153, 53, 62, 84, 168, 1002, 1001, 357, 128, 1225, 588, 1211, 785,
    1157, 840, 636, 472, 364, 373, 387, 287, 326, 280, 785, 754, 355, 672, 420, 40,
    74, 654, 273, 529, 376, 708, 314, 171, 151, 564, 41, 92, 435, 303, 429, 404,
    350, 47, 464, 678, 664, 222, 141, 111, 83, 102, 53, 174, 197, 174, 24, 1379,
    100, 3618, 857, 2129, 1862, 6262, 1122, 1003, 1051, 3482, 130, 365, 2395, 1427, 3403, 3278,
    1614, 124, 3403, 3226, 4843, 1711, 593, 437, 710, 696, 125, 365, 68, 363, 8, 1,
    16, 19, 12, 6, 4, 3, 3, 6, 3, 3, 1, 4, 5, 6, 2, 5,
    1, 1, 1, 2, 5, 4, 2, 2, 1, 3, 1, 1, 2, 1, 2, 4,
    1, 6, 1, 3, 4, 3, 17, 6, 5, 2, 14, 6, 3, 3, 4, 3,
    14, 6, 20, 8, 6, 12, 3, 4, 19, 6, 6, 6, 6, 8, 15, 8,
    1, 1, 1, 5, 2, 1, 1, 1, 1, 2, 1, 1, 9, 1, 13, 8,
    70, 35, 1, 1, 1, 8, 2, 1, 1, 1, 1, 1, 1, 1, 1, 2,
    62, 2, 9, 2, 2, 4, 3, 2, 2, 3, 1, 1, 1, 1, 1, 2,
    2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
    // clang-format on
};

}  // namespace trawl
