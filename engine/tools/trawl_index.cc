// Builds one index segment from the documents on standard input.

#include <getopt.h>
#include <unistd.h>

#include <cstdio>
#include <cstdlib>
#include <string>
#include <string_view>
#include <vector>

#include "absl/status/status.h"
#include "absl/strings/numbers.h"
#include "absl/strings/str_cat.h"
#include "absl/strings/str_split.h"
#include "core/builder.h"
#include "core/segment.h"
#include "google/protobuf/io/zero_copy_stream_impl.h"
#include "google/protobuf/util/delimited_message_util.h"
#include "trawl/v1/trawl.pb.h"

namespace {

constexpr char kUsage[] =
    "Usage: trawl-index --out FILE [--generation NAME] [--shard N/COUNT] < DOCUMENTS\n"
    "       trawl-index --inspect FILE\n"
    "\n"
    "Builds a segment from trawl.v1.Document messages, each preceded by its size\n"
    "as a varint. trawl-ingest produces them. FILE appears only once it is complete.\n"
    "\n"
    "  --out FILE         where to write the segment\n"
    "  --generation NAME  the index build that the segment belongs to\n"
    "  --shard N/COUNT    which of its shards this is, from 0 (default 0/1)\n"
    "  --inspect FILE     check an existing segment and describe it as JSON\n"
    "  --help             show this message\n";

bool ParseShard(std::string_view text, trawl::SegmentIdentity* identity) {
  const std::vector<std::string_view> parts = absl::StrSplit(text, '/');
  return parts.size() == 2 && absl::SimpleAtoi(parts[0], &identity->shard) &&
         absl::SimpleAtoi(parts[1], &identity->shard_count);
}

absl::Status Build(const std::string& out, const trawl::SegmentIdentity& identity) {
  auto builder = trawl::SegmentBuilder::Create(out, identity);
  if (!builder.ok()) return builder.status();
  google::protobuf::io::FileInputStream input(STDIN_FILENO);
  trawl::v1::Document document;
  while (true) {
    bool clean_eof = false;
    document.Clear();
    if (!google::protobuf::util::ParseDelimitedFromZeroCopyStream(&document, &input, &clean_eof)) {
      if (clean_eof && input.GetErrno() == 0) break;
      return absl::DataLossError(
          absl::StrCat("the input is cut off or damaged after ", (*builder)->doc_count(), " documents"));
    }
    if (auto s = (*builder)->Add(document.repo(), document.path(), document.content()); !s.ok()) return s;
  }
  return (*builder)->Finish();
}

absl::Status Inspect(const std::string& path) {
  const auto segment = trawl::Segment::Open(path);
  if (!segment.ok()) return segment.status();
  const trawl::SegmentIdentity& identity = (*segment)->identity();
  const trawl::SegmentStats s = (*segment)->stats();
  std::printf(
      "{\"generation\": \"%s\", \"shard\": %u, \"shard_count\": %u, \"files\": %u, "
      "\"trigrams\": %u, \"postings\": %llu, \"file_bytes\": %llu, "
      "\"content_bytes\": %llu, \"index_bytes\": %llu, \"posting_bytes\": %llu}\n",
      identity.generation.c_str(), identity.shard, identity.shard_count, s.doc_count, s.trigram_count,
      static_cast<unsigned long long>(s.posting_count),
      static_cast<unsigned long long>(s.file_bytes), static_cast<unsigned long long>(s.content_bytes),
      static_cast<unsigned long long>(s.index_bytes()), static_cast<unsigned long long>(s.posting_bytes));
  return absl::OkStatus();
}

}  // namespace

int main(int argc, char** argv) {
  std::string out;
  std::string inspect;
  trawl::SegmentIdentity identity;
  static constexpr option kOptions[] = {
      {"out", required_argument, nullptr, 'o'},
      {"generation", required_argument, nullptr, 'g'},
      {"shard", required_argument, nullptr, 's'},
      {"inspect", required_argument, nullptr, 'i'},
      {"help", no_argument, nullptr, 'h'},
      {nullptr, 0, nullptr, 0},
  };
  for (int c; (c = getopt_long(argc, argv, "h", kOptions, nullptr)) != -1;) {
    switch (c) {
      case 'o':
        out = optarg;
        break;
      case 'g':
        identity.generation = optarg;
        break;
      case 's':
        if (!ParseShard(optarg, &identity)) {
          std::fputs(kUsage, stderr);
          return 2;
        }
        break;
      case 'i':
        inspect = optarg;
        break;
      case 'h':
        std::fputs(kUsage, stdout);
        return EXIT_SUCCESS;
      default:
        std::fputs(kUsage, stderr);
        return 2;
    }
  }
  if (optind != argc || out.empty() == inspect.empty()) {
    std::fputs(kUsage, stderr);
    return 2;
  }
  const absl::Status status = out.empty() ? Inspect(inspect) : Build(out, identity);
  if (!status.ok()) {
    std::fprintf(stderr, "trawl-index: %s\n", std::string(status.message()).c_str());
    return EXIT_FAILURE;
  }
  return EXIT_SUCCESS;
}
