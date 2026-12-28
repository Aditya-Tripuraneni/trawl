#!/usr/bin/env bash
# Runs the finder fuzzer on x86-64 in a container, so that the AVX2 code is
# also tested from a machine with an Arm processor. Needs Docker, with an
# emulator that knows AVX2 (Docker Desktop's does).
#
# usage: engine/fuzz/run_x86.sh [SECONDS]
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
seconds="${1:-600}"

# The search for leaks at exit does not work under emulation.
docker run --rm --cpus 1 --platform linux/amd64 --volume "$root/engine:/engine:ro" amd64/alpine:3 sh -euc "
  apk add --quiet --no-progress clang compiler-rt g++ musl-dev
  grep -qw avx2 /proc/cpuinfo || { echo 'error: this processor has no AVX2' >&2; exit 1; }
  clang++ -std=c++20 -O2 -g -fsanitize=fuzzer,address -I /engine/src \
    /engine/fuzz/finder_fuzzer.cc /engine/src/core/literal.cc /engine/src/core/window.cc -o /tmp/finder_fuzzer
  mkdir /tmp/corpus
  ASAN_OPTIONS=detect_leaks=0 /tmp/finder_fuzzer -max_len=2048 -max_total_time=$seconds -print_final_stats=1 -artifact_prefix=/tmp/ /tmp/corpus
"
