// Opens damaged segments and, if they are accepted, reads everything in them.
// Nothing may be read out of bounds, whatever the file holds.

#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>
#include <string_view>

#include "core/searcher.h"
#include "core/segment.h"
#include "segment_image.h"

namespace {

// Makes sure that the bytes are really read.
volatile unsigned g_sink;

void ReadAll(std::string_view bytes) {
  unsigned sum = 0;
  for (const char c : bytes) sum += static_cast<unsigned char>(c);
  g_sink = g_sink + sum;
}

void ReadEverything(const trawl::Segment& segment) {
  for (uint32_t i = 0; i < segment.doc_count(); ++i) {
    const trawl::DocView doc = segment.doc(i);
    ReadAll(doc.repo);
    ReadAll(doc.path);
    ReadAll(doc.content);
  }
  for (uint32_t i = 0; i < segment.chunk_count(); ++i) {
    const trawl::ChunkRecord& c = segment.chunk(i);
    ReadAll(segment.doc(c.doc).content.substr(c.begin, c.end - c.begin));
  }
}

void Require(bool condition, const char* what) {
  if (condition) return;
  std::fprintf(stderr, "WRONG: %s\n", what);
  std::abort();
}

// All of a segment is one readable mapping, so the address sanitizer cannot
// see one part of it being read as if it were another. That would show in the
// answer, though: everything in it has to come from the file it names.
void Search(const trawl::Segment& segment, const char* pattern, bool ignore_case) {
  trawl::SearchOptions options;
  options.pattern = pattern;
  options.ignore_case = ignore_case;
  options.max_files = options.max_lines_per_file = 1000;
  const auto result = trawl::Search(segment, options);
  Require(result.ok(), "a valid pattern is refused");
  for (const trawl::FileMatch& file : result->files) {
    Require(file.doc < segment.doc_count(), "a file that does not exist");
    const trawl::DocView doc = segment.doc(file.doc);
    Require(file.path == doc.path && file.repo == doc.repo, "a file under the wrong name");
    for (const trawl::LineMatch& line : file.lines) {
      Require(doc.content.find(line.text) != std::string_view::npos, "a line that is not in the file");
    }
  }
}

}  // namespace

// Most mutations break a checksum, and then only the checksum is tested. So
// repair the header nine times out of ten.
extern "C" size_t LLVMFuzzerMutate(uint8_t* data, size_t size, size_t max_size);
extern "C" size_t LLVMFuzzerCustomMutator(uint8_t* data, size_t size, size_t max_size, unsigned seed) {
  if (size < sizeof(trawl::SegmentHeader) && max_size >= 4096) {
    const std::string image =
        trawl::fuzzing::MakeImage({"int foo(void);\nfoo bar\n", "", "FOO ma\u017Fk\nbarfoo", "abcabcabc\n"}, 1);
    // Were the image refused, every input made from it would be too, and the
    // fuzzer would run for hours without testing anything.
    Require(trawl::fuzzing::OpenImage(image.data(), image.size()).ok(), "a valid segment is refused");
    std::memcpy(data, image.data(), image.size());
    size = image.size();
  }
  size = LLVMFuzzerMutate(data, size, max_size);
  if (seed % 10 != 0 && size >= sizeof(trawl::SegmentHeader)) trawl::fuzzing::RepairHeader(data, size);
  return size;
}

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
  const auto segment = trawl::fuzzing::OpenImage(data, size);
  if (!segment.ok()) return 0;
  ReadEverything(**segment);
  // One for each way to evaluate a query: AND, OR, both, everything, and the
  // files that are always candidates when ignoring case.
  for (const char* pattern : {"foo", "foo|bar", "(foo|abc).*bar", "o", "^$"}) Search(**segment, pattern, false);
  Search(**segment, "mask", true);
  return 0;
}
