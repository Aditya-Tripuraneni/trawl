#!/usr/bin/env bash
# Runs the benchmarks from nothing to results in bench/results/: fetches the
# corpora, builds everything, and measures.
#
# usage: bench/run.sh [CORPUS [PART...]]
#
#   CORPUS is linux (default), mix, huge, or small to try it out. The parts are
#   failover, compare and tail; by default all that make sense for the corpus.
#   The part prepare only downloads and builds what is missing, which happens
#   before every other part too, so that the next run needs no network. The part
#   check builds Trawl's index and sees whether every query gets a complete answer.
#
#   REHEARSAL=1 bench/run.sh     every step once, on 5 cores (or CORES=N), to see
#                                that all works and all counts agree; its reports
#                                say that the times are not to be used
#
#   bench/run.sh --clean         deletes everything that the benchmarks put into
#                                data/, but not the results
#
# Needs git, go, ripgrep, and what the engine is built with (see docs/development.md).
# Close other programs first; anything else that runs is in the numbers.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
corpus="${1:-linux}"

# What this script, fetch.sh and rollout/run.sh create, apart from bench/results/.
generated=(data/bench.noindex data/tools/zoekt-index data/tools/zoekt-webserver data/tools/kind data/src/ripgrep.git)
while IFS=$'\t' read -r name _; do
  [[ -z "$name" || "$name" == \#* ]] || generated+=("data/src/$name.git")
done <bench/corpora.tsv
if [[ "$corpus" == --clean ]]; then
  rm -rf -- "${generated[@]}"
  echo "deleted ${generated[*]}"
  exit
fi

shift || true
parts=" $* "
if (($# == 0)); then
  # What backup requests do depends on the replicas, not on the corpus, so one
  # of the smaller ones is enough for tail.
  case "$corpus" in
    linux | small) parts=" failover compare tail " ;;
    *) parts=" failover compare " ;;
  esac
fi
for part in $parts; do
  case "$part" in
    prepare | check | failover | compare | tail) ;;
    *)
      echo "error: no part $part; there are prepare, check, failover, compare and tail" >&2
      exit 2
      ;;
  esac
done

zoekt_version=v0.0.0-20261221125438-5405482efa87

command -v rg >/dev/null || {
  echo "error: ripgrep is not installed" >&2
  exit 1
}

bench/fetch.sh "$corpus"
make engine go
mkdir -p data/tools
for tool in zoekt-index zoekt-webserver; do
  # "go install" would need the network even for a version that it has.
  if [[ "$(go version -m "data/tools/$tool" 2>/dev/null)" == *"$zoekt_version"* ]]; then continue; fi
  GOBIN="$root/data/tools" go install "github.com/sourcegraph/zoekt/cmd/$tool@$zoekt_version"
done

# Built rather than started with "go run", which does not pass on the signal
# when this script is stopped, and would leave servers behind.
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
go build -o "$work/" ./bench/compare ./bench/tail ./bench/failover

# The larger corpora would take many hours with 20 runs of every query.
case "$corpus" in
  mix) reps=5 ;;
  huge) reps=3 ;;
  *) reps=20 ;;
esac
compare=("$work/compare" --corpus "$corpus" --reps "$reps")
if [[ "$corpus" == huge ]]; then
  # Its indexes do not fit on the disk or into memory together, and one scan of
  # all files takes ripgrep many seconds.
  compare+=(--one-at-a-time --ripgrep-reps 1 --limit 60s)
fi
tail=("$work/tail" --corpus "$corpus")
if [[ -n "${REHEARSAL:-}" ]]; then
  compare+=(--rehearsal --reps 1 --throughput 1s --cores "${CORES:-5}")
  # At the real rate, because whether that works is part of what to find out.
  tail+=(--rehearsal --seconds 20 --rounds 1)
fi

if [[ "$parts" == *" check "* ]]; then
  "${compare[@]}" --check-only
  if [[ "$corpus" == linux ]]; then
    "${compare[@]}" --check-only --queries bench/queries-ripgrep.jsonl
  fi
fi
if [[ "$parts" == *" failover "* ]]; then
  "$work/failover"
fi
if [[ "$parts" == *" compare "* ]]; then
  "${compare[@]}"
  if [[ "$corpus" == linux ]]; then
    "${compare[@]}" --queries bench/queries-ripgrep.jsonl
  fi
fi
if [[ "$parts" == *" tail "* ]]; then
  "${tail[@]}"
fi

present=()
for path in "${generated[@]}"; do
  if [[ -e "$path" ]]; then present+=("$path"); fi
done
echo
echo "The clones, exported files and indexes take $(du -ch "${present[@]}" | awk 'END {print $1}') in data/."
echo "To delete them: bench/run.sh --clean"
