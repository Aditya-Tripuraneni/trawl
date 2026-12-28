#!/bin/sh
# Runs inside the ingest Job, one step per container: clone, build, publish.
set -eu

case "${1:-}" in
  clone)
    mkdir -p /work/src
    printf '%s\n' "$TRAWL_REPOS" | while read -r name url rev; do
      [ -n "$name" ] || continue
      # A retried step starts over rather than trusting half a clone.
      rm -rf "/work/src/$name.git"
      echo "cloning $name $rev"
      git clone --quiet --bare --depth 1 --single-branch --branch "$rev" "$url" "/work/src/$name.git"
    done
    ;;

  build)
    set --
    while read -r name _ rev; do
      [ -n "$name" ] || continue
      set -- "$@" --repo "$name=/work/src/$name.git@$rev"
    done <<REPOS
$TRAWL_REPOS
REPOS
    exec trawl-ingest "$@" --shards "$TRAWL_SHARDS" --out /work/index
    ;;

  publish)
    generation="$(readlink /work/index/current)"
    generation="$(basename "$generation")"
    echo "publishing generation $generation"
    mkdir -p "/index/$generation"
    cp /work/index/"$generation"/* "/index/$generation/"
    # Last, so that CURRENT never names a generation that is not all there.
    # A plain file, because an object store has no symbolic links to swap.
    printf '%s\n' "$generation" > /index/CURRENT
    ;;

  *)
    echo "usage: $0 clone|build|publish" >&2
    exit 2
    ;;
esac
