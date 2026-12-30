#!/usr/bin/env bash
# Builds the Go programs, and puts them into an archive together with the C++ ones.
#
# usage: package.sh VERSION ENGINE LICENSES ARCHIVE
#
# ENGINE is what build-engine.sh wrote, and LICENSES the directory licenses of its
# DEPS. ARCHIVE is a .tar.gz file.
set -euo pipefail

if [[ $# -ne 4 ]]; then
  echo "usage: $0 VERSION ENGINE LICENSES ARCHIVE" >&2
  exit 2
fi
source="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'chmod -R u+w "$work"; rm -rf -- "$work"' EXIT
root="$work/trawl"
mkdir -p "$root/licenses"

cp "$2/trawl-index" "$2/trawl-shard" "$root/"
(
  cd "$source"
  export CGO_ENABLED=0
  go build -trimpath -ldflags "-s -w -X main.version=$1" -o "$root/" ./cmd/trawl ./cmd/trawl-ingest ./cmd/trawl-server
  # The licences of the modules that are in these programs, and of Go itself.
  go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' \
    ./cmd/trawl ./cmd/trawl-ingest ./cmd/trawl-server | sort -u |
    while read -r module dir; do
      cat "$dir"/LICENSE* >"$root/licenses/${module//\//_}.txt"
    done
  goroot="$(go env GOROOT)"
  cat "$goroot/LICENSE" >"$root/licenses/go.txt" 2>/dev/null ||
    cat "$goroot/../LICENSE" >"$root/licenses/go.txt" # where Homebrew puts it
)
cp "$3"/*.txt "$root/licenses/"
cp -R "$source/LICENSE" "$source/README.md" "$source/docs" "$root/"
tar -czf "$4" -C "$work" trawl
