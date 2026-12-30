#!/usr/bin/env bash
# Tries what is in an archive the way someone would who just downloaded it. Needs
# nothing but git, so that it finds out if the programs need more.
#
# usage: test.sh ARCHIVE VERSION
set -euo pipefail

work="$(mktemp -d /tmp/trawl-test.XXXX)" # short, for the sockets
export TRAWL_CACHE="$work/cache"
trap '"$work/trawl/trawl" -clear || true; rm -rf -- "$work"' EXIT
tar -xzf "$1" -C "$work"
trawl="$work/trawl/trawl"

expect() { # what, wanted, got
  if [[ "$3" != "$2" ]]; then
    printf 'error: %s: expected\n%s\nbut got\n%s\n' "$1" "$2" "$3" >&2
    cat "$TRAWL_CACHE"/*/log >&2 || true
    exit 1
  fi
}

expect version "trawl $2" "$("$trawl" -version)"
"$work/trawl/trawl-server" -help 2>/dev/null
"$work/trawl/trawl-ingest" --help >/dev/null

mkdir "$work/project"
cd "$work/project"
git init --quiet
printf 'package main\n\nfunc main() { greet() }\n' >main.go
git add main.go
git -c user.name=Test -c user.email=test@example.com commit --quiet --message=test
expect search 'main.go:3:func main() { greet() }' "$("$trawl" 'gre+t\(')"

request() { printf '{"jsonrpc":"2.0","id":%s,"method":"%s","params":%s}\n' "$@"; }
answers="$(
  {
    request 1 initialize '{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}'
    printf '{"jsonrpc":"2.0","method":"notifications/initialized"}\n'
    request 2 tools/call '{"name":"search","arguments":{"pattern":"greet"}}'
    sleep 3 # the end of the input ends the program
  } | "$trawl" -mcp
)"
if [[ "$answers" != *'1 matching line in 1 file, all shown.'* ]]; then
  echo "error: no answer for an agent, but: $answers" >&2
  exit 1
fi
echo "$1 works"
