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
    built="${WORK:-/work}/index" # only the test has them elsewhere
    index="${INDEX:-/index}"
    generation="$(readlink "$built/current")"
    generation="$(basename "$generation")"

    # A generation with a manifest is complete. Shards may be copying from it, so it
    # is not written again when a Job is retried or an older index comes back.
    if [ -e "$index/$generation/manifest.json" ]; then
      echo "generation $generation is there already"
    else
      echo "copying generation $generation"
      mkdir -p "$index/$generation"
      cp "$built/$generation"/shard-*.seg "$index/$generation/"
      cp "$built/$generation/manifest.json" "$index/$generation/"
    fi

    # Plain files, because an object store has no symbolic links to swap. Shards
    # read CURRENT and then PREVIOUS, so written in the other order they never miss
    # the generation that was current until now. If this stops halfway, both name
    # the same one, which is as good as having no previous one.
    current=""
    if [ -e "$index/CURRENT" ]; then current="$(cat "$index/CURRENT")"; fi
    if [ "$generation" != "$current" ]; then
      if [ -n "$current" ]; then printf '%s\n' "$current" > "$index/PREVIOUS"; fi
      printf '%s\n' "$generation" > "$index/CURRENT"
      echo "generation $generation is now the current one"
    fi

    # Shards need no others. If one is still copying another, because it started
    # before the last two updates, it either still gets the whole file, or its copy
    # fails and it starts over with what CURRENT names by then. So nothing here has
    # to wait for it.
    previous=""
    if [ -e "$index/PREVIOUS" ]; then previous="$(cat "$index/PREVIOUS")"; fi
    for dir in "$index"/????????????????; do
      old="$(basename "$dir")"
      case "$old" in
        "$generation" | "$previous" | *[!0-9a-f]*) continue ;;
      esac
      echo "deleting generation $old"
      rm -f "$dir/manifest.json" # first: without it the rest does not count as complete
      rm -rf "$dir"
    done
    ;;

  *)
    echo "usage: $0 clone|build|publish" >&2
    exit 2
    ;;
esac
