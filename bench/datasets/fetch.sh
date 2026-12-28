#!/usr/bin/env bash
# Fetches the regular expressions and texts that engine/validation runs on, into
# data/regexes/download. Everything is pinned by commit or checksum, and nothing
# is redistributed here. Safe to rerun.
#
#   Lingua Franca    537,806 regexes extracted from 193,524 packages in eight
#                    languages, plus those posted on Stack Overflow and
#                    RegExLib. Davis et al., "Why Aren't Regular Expressions a
#                    Lingua Franca?", ESEC/FSE 2019. MIT licence; the posts
#                    from Stack Overflow are CC BY-SA.
#   Go               the test data of package regexp, which includes RE2's own
#                    exhaustive tests and Glenn Fowler's POSIX tests. BSD-3.
#   RE2              its test sources, for the patterns in them. BSD-3.
#   rust-lang/regex  its test suite. MIT or Apache-2.0.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
dest="$root/data/regexes/download"
mkdir -p "$dest"
cd "$dest"

# fetch URL FILE SHA256
fetch() {
  if [[ -f "$2" ]] && echo "$3  $2" | shasum -a 256 --check --status; then
    echo "ok      $2"
    return
  fi
  echo "getting $2"
  mkdir -p "$(dirname "$2")"
  curl --fail --silent --show-error --location --retry 3 --output "$2.partial" "$1"
  if ! echo "$3  $2.partial" | shasum -a 256 --check --status; then
    echo "error: $1 does not have the expected checksum; it is in $dest/$2.partial" >&2
    exit 1
  fi
  mv -- "$2.partial" "$2"
}

# clone URL DIRECTORY COMMIT: git checks the contents against the commit's hash.
clone() {
  if [[ "$(git -C "$2" rev-parse --verify --quiet HEAD 2>/dev/null)" == "$3" ]]; then
    echo "ok      $2"
    return
  fi
  echo "getting $2"
  git init --quiet --initial-branch=main "$2"
  git -C "$2" fetch --quiet --depth 1 "$1" "$3"
  git -C "$2" -c advice.detachedHead=false checkout --quiet FETCH_HEAD
}

# doi:10.5281/zenodo.3264018, an archive of github.com/VTLeeLab/LinguaFranca-FSE19 at v1.0
fetch "https://zenodo.org/api/records/3264018/files/VTLeeLab/LinguaFranca-FSE19-v1.0.zip/content" \
  linguafranca-v1.0.zip 6ded02eb97c0e51d88e3c60e59530d8b5229415b6b2d3e78554cccd1380fb68e

go_data="https://raw.githubusercontent.com/golang/go/f5502b774a978526436e7e00b1ddcdd37467d183/src/regexp/testdata"
while read -r sum name; do fetch "$go_data/$name" "go/$name" "$sum"; done <<'SUMS'
b6876d87b65a31a3d909f58f7100d9f7b501dfd4c79c3e6a73c50868de434c9d re2-search.txt
f1253bff45157cd2a71d7729e11a19ad8ae15efdc0af00fe0939289e6e1a4ec8 re2-exhaustive.txt.bz2
4fafe8de5fc2462cedbb9af53314fb4bb1d5418142970ed0ace69210b18fe4a4 basic.dat
d0cd1f1e7774d01138002ee80262f3cb5fe7ef44d1c7f5c538d3953b409a5eca repetition.dat
b3efa203749c79e51e4e9cb8cfd378bb8139bcdefc49d97f71e80218db2fc39b nullsubexpr.dat
SUMS

clone https://github.com/google/re2.git re2 bacc11854a14cb9dc628f95a489c611a15268431               # 2026-12-08
clone https://github.com/rust-lang/regex.git rust-regex fde4946d4a3cb367338a21493ec91ec7106a12b4
