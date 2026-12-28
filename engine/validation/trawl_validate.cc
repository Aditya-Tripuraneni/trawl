// Checks that the engine finds exactly what a plain RE2 scan finds, for every
// pattern in a file.

#include <getopt.h>
#include <unistd.h>

#include <algorithm>
#include <atomic>
#include <cerrno>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <filesystem>
#include <string>
#include <thread>
#include <utility>
#include <vector>

#include "absl/status/status.h"
#include "absl/status/statusor.h"
#include "absl/strings/numbers.h"
#include "absl/strings/str_cat.h"
#include "cases.h"
#include "check.h"
#include "corpus.h"
#include "long_lines.h"
#include "report.h"

namespace trawl::validation {
namespace {

constexpr char kUsage[] =
    "Usage: trawl-validate --patterns FILE [--segment FILE] [--batch N | --long-lines] [options]\n"
    "\n"
    "Runs every pattern through the engine and through a plain RE2 scan of every\n"
    "line, and reports each difference. Exits with status 1 if there is any.\n"
    "\n"
    "  --patterns FILE  one JSON string per line, or a JSON array of a pattern and\n"
    "                   texts made from it\n"
    "  --segment FILE   the files to search\n"
    "  --batch N        instead, search a new segment for every N patterns, made of\n"
    "                   their texts and the files in --segment, if given\n"
    "  --long-lines     instead, search long lines made for each pattern, in which\n"
    "                   it matches where the engine cuts them into pieces\n"
    "  --left-out FILE  write down the patterns for which the engine left out lines\n"
    "  --skip N         leave out the first N patterns\n"
    "  --stride N       use only every Nth pattern\n"
    "  --regex-only     leave out the runs that take each pattern as a literal\n"
    "  --budget-ms N    time for one plain scan before giving up on it (5000)\n"
    "  --threads N      (4)\n"
    "  --help           show this message\n";

struct Config {
  std::string patterns;
  std::string segment;
  std::string left_out;
  size_t batch = 0;
  bool long_lines = false;
  size_t skip = 0;
  size_t stride = 1;
  size_t modes = kModeCount;
  std::chrono::milliseconds budget{5000};
  int threads = 4;
};

void CheckCase(const Corpus& corpus, const Case& c, const Config& config, Report* report) {
  for (size_t m = 0; m < config.modes; ++m) {
    const auto mode = static_cast<Mode>(m);
    const Query query = MakeQuery(c.pattern, mode);
    report->Add(query, mode, Check(corpus, query, config.budget));
  }
}

// Builds a segment that has no name any more when this returns. While it is
// open, it stays mapped.
absl::StatusOr<Corpus> BuildUnnamed(size_t number, const std::vector<Document>& documents) {
  const std::string file =
      (std::filesystem::temp_directory_path() / absl::StrCat("trawl-validate-", ::getpid(), "-", number, ".seg"))
          .string();
  auto corpus = Corpus::Build(file, documents);
  std::error_code ignored;
  std::filesystem::remove(file, ignored);
  return corpus;
}

// Each mode gets its own lines, since where the engine cuts them depends on the
// size of the compiled pattern.
absl::Status CheckOnLongLines(size_t number, const Case& c, const Config& config, Report* report) {
  for (size_t m = 0; m < config.modes; ++m) {
    const auto mode = static_cast<Mode>(m);
    const Query query = MakeQuery(c.pattern, mode);
    const std::vector<Document> documents = LongLinesFor(query, c.texts);
    const auto corpus = BuildUnnamed(number, documents);
    if (!corpus.ok()) return corpus.status();
    report->Add(query, mode, Check(*corpus, query, config.budget));
  }
  return absl::OkStatus();
}

// Every text as a file of its own, so that the index has something to tell
// apart, and all of them again in one file, so that some files span chunks.
std::vector<Document> DocumentsFor(const std::vector<Case>& cases, size_t begin, size_t end) {
  std::vector<Document> out;
  std::string all;
  for (size_t i = begin; i < end; ++i) {
    for (const std::string& text : cases[i].texts) {
      out.push_back({.path = absl::StrCat(i, "/", out.size()), .content = text});
      absl::StrAppend(&all, text, i % 5 == 0 ? "\r\n" : "\n");
    }
  }
  out.push_back({.path = "all", .content = std::move(all)});
  return out;
}

// Calls `work(i)` for every i below `count` on several threads. The first error
// stops all of them.
template <typename Work>
absl::Status InParallel(int threads, size_t count, Work work) {
  std::atomic<size_t> next{0};
  std::atomic<bool> failed{false};
  std::vector<absl::Status> statuses(static_cast<size_t>(threads));
  std::vector<std::thread> pool;
  for (absl::Status& status : statuses) {
    pool.emplace_back([&] {
      for (size_t i = next++; i < count && !failed; i = next++) {
        status = work(i);
        if (!status.ok()) failed = true;
      }
    });
  }
  for (std::thread& t : pool) t.join();
  for (absl::Status& status : statuses) {
    if (!status.ok()) return status;
  }
  return absl::OkStatus();
}

absl::Status Validate(const Config& config, Report* report) {
  auto read = ReadCases(config.patterns);
  if (!read.ok()) return read.status();
  std::vector<Case> cases;
  for (size_t i = config.skip; i < read->size(); i += config.stride) cases.push_back(std::move((*read)[i]));

  if (config.long_lines) {
    std::fprintf(stderr, "%zu patterns, each with its own long lines\n", cases.size());
    return InParallel(config.threads, cases.size(),
                      [&](size_t i) { return CheckOnLongLines(i, cases[i], config, report); });
  }

  std::vector<Document> shared;
  if (!config.segment.empty()) {
    auto segment = Segment::Open(config.segment);
    if (!segment.ok()) return segment.status();
    const Corpus corpus(*std::move(segment));
    if (config.batch == 0) {
      std::fprintf(stderr, "%zu patterns, %u files, %zu lines\n", cases.size(), corpus.segment().doc_count(),
                   corpus.lines().size());
      return InParallel(config.threads, cases.size(), [&](size_t i) {
        CheckCase(corpus, cases[i], config, report);
        return absl::OkStatus();
      });
    }
    shared = corpus.Documents();
  }

  const size_t batches = (cases.size() + config.batch - 1) / config.batch;
  std::fprintf(stderr, "%zu patterns in %zu batches\n", cases.size(), batches);
  return InParallel(config.threads, batches, [&](size_t b) {
    const size_t begin = b * config.batch;
    const size_t end = std::min(begin + config.batch, cases.size());
    std::vector<Document> documents = DocumentsFor(cases, begin, end);
    documents.insert(documents.end(), shared.begin(), shared.end());
    const auto corpus = BuildUnnamed(b, documents);
    if (!corpus.ok()) return corpus.status();
    for (size_t i = begin; i < end; ++i) CheckCase(*corpus, cases[i], config, report);
    return absl::OkStatus();
  });
}

template <typename T>
T NumberOrDie(const char* flag, int min) {
  int value = 0;
  if (!absl::SimpleAtoi(optarg, &value) || value < min) {
    std::fprintf(stderr, "trawl-validate: --%s needs a number of at least %d\n", flag, min);
    std::exit(2);
  }
  return static_cast<T>(value);
}

Config ParseFlags(int argc, char** argv) {
  static constexpr option kOptions[] = {
      {"patterns", required_argument, nullptr, 'p'},
      {"segment", required_argument, nullptr, 's'},
      {"batch", required_argument, nullptr, 'b'},
      {"long-lines", no_argument, nullptr, 'l'},
      {"left-out", required_argument, nullptr, 'o'},
      {"skip", required_argument, nullptr, 'k'},
      {"stride", required_argument, nullptr, 'n'},
      {"regex-only", no_argument, nullptr, 'r'},
      {"budget-ms", required_argument, nullptr, 'm'},
      {"threads", required_argument, nullptr, 't'},
      {"help", no_argument, nullptr, 'h'},
      {nullptr, 0, nullptr, 0},
  };
  Config config;
  for (int flag; (flag = getopt_long(argc, argv, "", kOptions, nullptr)) != -1;) {
    switch (flag) {
      case 'p':
        config.patterns = optarg;
        break;
      case 's':
        config.segment = optarg;
        break;
      case 'b':
        config.batch = NumberOrDie<size_t>("batch", 1);
        break;
      case 'l':
        config.long_lines = true;
        break;
      case 'o':
        config.left_out = optarg;
        break;
      case 'k':
        config.skip = NumberOrDie<size_t>("skip", 0);
        break;
      case 'n':
        config.stride = NumberOrDie<size_t>("stride", 1);
        break;
      case 'r':
        config.modes = kLiteral;
        break;  // the modes before this one
      case 'm':
        config.budget = std::chrono::milliseconds(NumberOrDie<int>("budget-ms", 1));
        break;
      case 't':
        config.threads = NumberOrDie<int>("threads", 1);
        break;
      case 'h':
        std::fputs(kUsage, stdout);
        std::exit(0);
      default:
        std::fputs(kUsage, stderr);
        std::exit(2);
    }
  }
  const bool has_text = !config.segment.empty() || config.batch > 0;
  if (optind != argc || config.patterns.empty() || has_text == config.long_lines) {
    std::fputs(kUsage, stderr);
    std::exit(2);
  }
  return config;
}

int Main(int argc, char** argv) {
  const Config config = ParseFlags(argc, argv);
  const auto start = std::chrono::steady_clock::now();
  std::FILE* left_out = nullptr;
  if (!config.left_out.empty() && (left_out = std::fopen(config.left_out.c_str(), "w")) == nullptr) {
    std::fprintf(stderr, "trawl-validate: %s\n",
                 absl::ErrnoToStatus(errno, absl::StrCat("opening ", config.left_out)).ToString().c_str());
    return 2;
  }
  Report report(stderr, left_out);
  const absl::Status status = Validate(config, &report);
  report.Print(stdout);
  report.PrintLeftOut(stderr);
  if (left_out != nullptr && std::fclose(left_out) != 0)
    std::fprintf(stderr, "trawl-validate: --left-out is cut short\n");
  const std::chrono::duration<double> took = std::chrono::steady_clock::now() - start;
  std::fprintf(stderr, "%.1f s\n", took.count());
  if (!status.ok()) {
    std::fprintf(stderr, "trawl-validate: %s\n", status.ToString().c_str());
    return 2;
  }
  return report.failures() == 0 ? 0 : 1;
}

}  // namespace
}  // namespace trawl::validation

int main(int argc, char** argv) { return trawl::validation::Main(argc, argv); }
