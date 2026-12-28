#!/usr/bin/env bash
# Builds the fuzz targets and runs one of them, or each in turn.
#
# usage: engine/fuzz/run.sh [search|segment|postings|finder|planner|all] [SECONDS] [JOBS]
#
# What it finds and what it learned stay in build-fuzz/work. Exits with an
# error if anything was found.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
which="${1:-all}"
seconds="${2:-600}"
jobs="${3:-4}"
llvm="${LLVM:-$(brew --prefix llvm 2>/dev/null || true)}"
build="${BUILD:-$root/build-fuzz}"

case "$which" in
  search | segment | postings | finder | planner | all) ;;
  *)
    echo "$0: there is no fuzzer called $which" >&2
    exit 2
    ;;
esac

# Prints what went wrong only if something did.
quietly() {
  local log="$build/build.log"
  "$@" >"$log" 2>&1 || {
    cat "$log" >&2
    exit 1
  }
}

mkdir -p "$build"
compiler=(${llvm:+-DCMAKE_CXX_COMPILER="$llvm/bin/clang++"})
quietly cmake -G Ninja -B "$build" -S "$root" -DTRAWL_FUZZ=ON -DTRAWL_SANITIZE=address,undefined ${compiler[@]+"${compiler[@]}"}
quietly ninja -C "$build" -j "$jobs" search_fuzzer segment_fuzzer postings_fuzzer finder_fuzzer
# Sanitizers enlarge stack frames, and this one is about the size of the stack.
quietly cmake -G Ninja -B "$build/plain" -S "$root" -DTRAWL_FUZZ=ON -DCMAKE_BUILD_TYPE=Release ${compiler[@]+"${compiler[@]}"}
quietly ninja -C "$build/plain" -j "$jobs" planner_fuzzer
python3 "$root/engine/fuzz/make_seeds.py" "$build/seeds"

# Abseil and RE2 come from a package manager and are not instrumented. A
# std::string or std::vector that they resize therefore looks overflown to the
# address sanitizer, which is the one check that has to be off.
export ASAN_OPTIONS="detect_container_overflow=0:${ASAN_OPTIONS:-}"
export UBSAN_OPTIONS="print_stacktrace=1:${UBSAN_OPTIONS:-}"

fuzz() {
  local name="$1" max_len="$2" from="$build"
  shift 2
  [[ "$name" == planner ]] && from="$build/plain"
  local work="$build/work/$name"
  mkdir -p "$work/corpus" "$work/crashes"
  echo "$name: $seconds s with $jobs jobs"
  "$from/engine/fuzz/${name}_fuzzer" -fork="$jobs" -max_total_time="$seconds" -max_len="$max_len" -timeout=25 \
    -rss_limit_mb=4096 -ignore_timeouts=0 -ignore_ooms=0 -artifact_prefix="$work/crashes/" "$@" \
    "$work/corpus" "$build/seeds/$name" || failed=1
  # The exit status says little: with -fork, libFuzzer turns that of a crash
  # into 0. The inputs that it saves do not lie.
  if [[ -n "$(ls "$work/crashes")" ]]; then
    echo "$name: FOUND SOMETHING, see $work/crashes (delete what is fixed)" >&2
    failed=1
  fi
}

failed=0
for name in search segment postings finder planner; do
  [[ "$which" == all || "$which" == "$name" ]] || continue
  case "$name" in
    search) fuzz search 1024 -dict="$root/engine/fuzz/regex.dict" ;;
    segment) fuzz segment 8192 ;;
    postings) fuzz postings 4096 ;;
    finder) fuzz finder 2048 ;;
    planner) fuzz planner 512 ;;
  esac
done
exit "$failed"
