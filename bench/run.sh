#!/usr/bin/env bash
# Runs the benchmarks from nothing to results in bench/results/: fetches the
# corpora, builds everything, and measures.
#
# usage: bench/run.sh [CORPUS]     linux (default), mix, or small to try it out
#
# Needs git, go, ripgrep, and what the engine is built with (see the README).
# Close other programs first; anything else that runs is in the numbers.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
corpus="${1:-linux}"
zoekt_version=v0.0.0-20261221125438-5405482efa87

command -v rg >/dev/null || {
  echo "error: ripgrep is not installed" >&2
  exit 1
}

bench/fetch.sh "$corpus"
make engine go
mkdir -p data/tools
for tool in zoekt-index zoekt-webserver; do
  GOBIN="$root/data/tools" go install "github.com/sourcegraph/zoekt/cmd/$tool@$zoekt_version"
done

# Built rather than started with "go run", which does not pass on the signal
# when this script is stopped, and would leave servers behind.
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
go build -o "$work/" ./bench/compare ./bench/tail ./bench/failover

# The larger corpus takes hours with the default of 20 runs of every query.
reps=20
if [[ "$corpus" == mix ]]; then reps=10; fi

"$work/failover"
"$work/compare" --corpus "$corpus" --reps "$reps"
if [[ "$corpus" == linux ]]; then
  "$work/compare" --corpus linux --reps "$reps" --queries bench/queries-ripgrep.jsonl
fi
"$work/tail" --corpus "$corpus"
