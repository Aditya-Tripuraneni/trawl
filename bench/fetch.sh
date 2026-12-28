#!/usr/bin/env bash
# Fetches the benchmark corpora listed in corpora.tsv as shallow bare clones
# under data/src/. Bare, because the ingester reads git objects and never needs
# a working tree, which halves the disk use.
#
# usage: bench/fetch.sh [CORPUS]     (default: all of them)
#
# Safe to rerun: a clone that is already at the pinned commit is left alone. A
# tag that no longer points at the pinned commit is an error, not a surprise in
# the results.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
src="$root/data/src"
list="$root/bench/corpora.tsv"
want="${1:-all}"

case "$want" in
  linux | mix | huge | small | all) ;;
  *)
    echo "usage: $0 [linux|mix|huge|small|all]" >&2
    exit 2
    ;;
esac

mkdir -p "$src"
partial=""
cleanup() {
  if [[ -n "$partial" ]]; then rm -rf -- "$partial"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

while IFS=$'\t' read -r name url tag commit corpora; do
  [[ -z "$name" || "$name" == \#* ]] && continue
  if [[ "$want" != all && ",$corpora," != *",$want,"* ]]; then continue; fi

  dest="$src/$name.git"
  if [[ -d "$dest" ]]; then
    have="$(git -C "$dest" rev-parse --verify --quiet "$tag^{commit}" || true)"
    if [[ "$have" == "$commit" ]]; then
      echo "ok      $name $tag"
      continue
    fi
    echo "error: $dest is at '${have:-nothing usable}', expected $commit ($tag)." >&2
    echo "       Move it away and run this again." >&2
    exit 1
  fi

  echo "cloning $name $tag from $url"
  # Clone beside the destination and rename, so that an interrupted clone is
  # never mistaken for a finished one.
  partial="$dest.partial.$$"
  git -c advice.detachedHead=false clone --quiet --bare --depth 1 \
    --single-branch --branch "$tag" "$url" "$partial"
  have="$(git -C "$partial" rev-parse --verify "$tag^{commit}")"
  if [[ "$have" != "$commit" ]]; then
    echo "error: $name $tag is now $have, but corpora.tsv pins $commit" >&2
    exit 1
  fi
  mv -- "$partial" "$dest"
  partial=""
done < "$list"

echo
du -sh "$src"/*.git
