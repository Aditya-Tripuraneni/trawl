// Searches a small segment for a pattern and compares the answer with a plain
// RE2 scan of every line. Covers the planner, the matcher, the evaluation of
// trigram queries and the searcher.

#include <fuzzer/FuzzedDataProvider.h>

#include <algorithm>
#include <cstdio>
#include <cstdlib>
#include <string>
#include <vector>

#include "absl/strings/escaping.h"
#include "absl/strings/str_split.h"
#include "check.h"
#include "corpus.h"
#include "segment_image.h"

namespace {

// Long enough for anything the planner distinguishes. Longer patterns mostly
// find out how slowly RE2 compiles nested repetitions.
constexpr size_t kMaxPattern = 96;
constexpr char kFileSeparator = '\x1E';

void Fail(const char* kind, const trawl::validation::Query& query, const trawl::validation::Disagreement& d) {
  std::fprintf(stderr, "WRONG %s: %s\n  pattern \"%s\"%s%s\n  text    \"%s\"  (file %u, line %u)\n", kind,
               d.what.c_str(), absl::CHexEscape(query.pattern).c_str(), query.ignore_case ? " ignoring case" : "",
               query.literal ? " as a literal" : "", absl::CHexEscape(d.text).c_str(), d.doc, d.line);
  std::abort();
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
  FuzzedDataProvider input(data, size);
  const int flags = input.ConsumeIntegral<uint8_t>();
  const size_t lines_per_chunk = input.ConsumeIntegralInRange<size_t>(1, 4);
  trawl::validation::Query query;
  query.ignore_case = (flags & 1) != 0;
  query.literal = (flags & 6) == 6;  // the less interesting case, so less often
  query.pattern = input.ConsumeRandomLengthString(kMaxPattern);
  // Every "{" can multiply the size of the compiled pattern by 1000.
  if (std::count(query.pattern.begin(), query.pattern.end(), '{') > 3) return -1;

  const std::vector<std::string> files = absl::StrSplit(input.ConsumeRemainingBytesAsString(), kFileSeparator);
  const std::string image = trawl::fuzzing::MakeImage(files, lines_per_chunk);
  auto segment = trawl::fuzzing::OpenImage(image.data(), image.size());
  if (!segment.ok()) {
    std::fprintf(stderr, "a valid segment is refused: %s\n", segment.status().ToString().c_str());
    std::abort();
  }
  const trawl::validation::Corpus corpus(*std::move(segment));
  const auto outcome = trawl::validation::Check(corpus, query, std::chrono::seconds(5));
  if (outcome.wrong_answer) Fail("answer", query, *outcome.wrong_answer);
  if (outcome.wrong_plan) Fail("plan", query, *outcome.wrong_plan);
  return 0;
}
