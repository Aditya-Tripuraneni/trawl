// Times searches over one real segment, single-threaded and in process, to see
// what a change to the engine does. The comparison with other tools is in
// bench/.
//
//   TRAWL_SEGMENT=data/.../shard-000.seg build/search_bench

#include <cstdio>
#include <cstdlib>
#include <memory>
#include <string>

#include "benchmark/benchmark.h"
#include "core/literal.h"
#include "core/planner.h"
#include "core/searcher.h"
#include "core/segment.h"
#include "core/trigram_query.h"

namespace trawl {
namespace {

std::shared_ptr<const Segment> segment;

struct Query {
  const char* name;
  const char* pattern;
  bool ignore_case = false;
};

constexpr Query kQueries[] = {
    {"rare_literal", "copy_process"},
    {"common_literal", "spin_lock_irqsave"},
    {"very_common_literal", "return"},
    {"no_match", "zqxjkvbpwm"},
    {"ignore_case", "EXPORT_symbol_gpl", true},
    {"word", "\\bkfree\\b"},
    {"regex_with_literal", "struct\\s+[a-z_]+_operations\\s+\\w+\\s*="},
    {"alternation", "(kmalloc|kzalloc|vmalloc)\\("},
    {"many_alternatives", "ERR_SYS|PME_TURN_OFF|LINK_REQ_RST|CFG_BME_EVT"},
    {"class_heavy", "[A-Z]{3}_[0-9]{4}_[A-Z]+"},
    {"anchored", "^static inline void [a-z]+_lock\\("},
    {"no_trigram", "[0-9]+ms"},
    {"short_literal", "if"},
    {"capitals", "[A-Z]{20}"},
    {"digits", "[0-9]{8}"},
    {"any_word", "\\w{5}\\s+\\w{5}\\s+\\w{5}\\s+\\w{5}\\s+\\w{5}"},
};

SearchOptions ToOptions(const Query& q) {
  SearchOptions o;
  o.pattern = q.pattern;
  o.ignore_case = q.ignore_case;
  return o;
}

void BM_Search(benchmark::State& state, const Query& q) {
  const SearchOptions options = ToOptions(q);
  SearchResult result;
  for (auto _ : state) result = *Search(*segment, options);
  // Such a search does less work, so its time says nothing.
  if (result.incomplete) return state.SkipWithError("the answer is incomplete");
  state.counters["scanned"] = static_cast<double>(result.files_scanned);
  state.counters["files"] = static_cast<double>(result.files_matched);
  state.counters["lines"] = static_cast<double>(result.lines_matched);
}

void BM_Index(benchmark::State& state, const Query& q) {
  const Plan plan = MakePlan(q.pattern, {.ignore_case = q.ignore_case});
  for (auto _ : state) benchmark::DoNotOptimize(Evaluate(plan.query, *segment));
}

void BM_Plan(benchmark::State& state, const Query& q) {
  for (auto _ : state) benchmark::DoNotOptimize(MakePlan(q.pattern, {.ignore_case = q.ignore_case}));
}

// Raw speed of the substring search over a string that is not there.
void BM_Literal(benchmark::State& state, bool simd, bool ignore_case) {
  std::string text;
  for (uint32_t i = 0; i < segment->doc_count() && text.size() < (16u << 20); ++i) text += segment->doc(i).content;
  const LiteralFinder finder("nonexistent_symbol", ignore_case);
  for (auto _ : state) benchmark::DoNotOptimize(simd ? finder.Find(text) : finder.FindScalar(text));
  state.SetBytesProcessed(static_cast<int64_t>(state.iterations() * text.size()));
}

}  // namespace
}  // namespace trawl

int main(int argc, char** argv) {
  const char* path = std::getenv("TRAWL_SEGMENT");
  auto opened = trawl::Segment::Open(path == nullptr ? "" : path);
  if (!opened.ok()) {
    std::fprintf(stderr, "Set TRAWL_SEGMENT to a segment file. %s\n", opened.status().ToString().c_str());
    return EXIT_FAILURE;
  }
  trawl::segment = *std::move(opened);
  for (const auto& q : trawl::kQueries) {
    benchmark::RegisterBenchmark(std::string("Search/") + q.name, trawl::BM_Search, q)->Unit(benchmark::kMicrosecond);
    benchmark::RegisterBenchmark(std::string("Index/") + q.name, trawl::BM_Index, q)->Unit(benchmark::kMicrosecond);
    benchmark::RegisterBenchmark(std::string("Plan/") + q.name, trawl::BM_Plan, q)->Unit(benchmark::kMicrosecond);
  }
  benchmark::RegisterBenchmark("Literal/simd", trawl::BM_Literal, true, false);
  benchmark::RegisterBenchmark("Literal/scalar", trawl::BM_Literal, false, false);
  benchmark::RegisterBenchmark("Literal/simd_ignore_case", trawl::BM_Literal, true, true);
  benchmark::RegisterBenchmark("Literal/scalar_ignore_case", trawl::BM_Literal, false, true);
  benchmark::Initialize(&argc, argv);
  benchmark::RunSpecifiedBenchmarks();
}
