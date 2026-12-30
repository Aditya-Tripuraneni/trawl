#!/usr/bin/env bash
# Builds trawl-index and trawl-shard so that they run on machines where nothing
# has been installed for them: they contain every library but the system's own.
#
# usage: build-engine.sh DEPS OUT
#
# DEPS is where the libraries are, or will be: if it is empty, it first builds them,
# which takes half an hour. Needs cmake, ninja, curl and a C++20 compiler; on
# Linux also the development packages of OpenSSL and zlib, and on a Mac
# Homebrew's openssl@3. Linux programs need a glibc at least as new as the one
# here, so build them on an old system.
set -euo pipefail

if [[ $# -ne 2 ]]; then
  echo "usage: $0 DEPS OUT" >&2
  exit 2
fi
source="$(cd "$(dirname "$0")/.." && pwd)"
mkdir -p "$1" "$2"
deps="$(cd "$1" && pwd)"
out="$(cd "$2" && pwd)"

options=(-DOPENSSL_USE_STATIC_LIBS=ON)
if [[ "$(uname)" == Darwin ]]; then
  export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-15.0}"
  openssl="$(brew --prefix openssl@3)"
  export OPENSSL_ROOT_DIR="$openssl"
  openssl_license="$openssl/LICENSE.txt"
  options+=(-DCMAKE_EXE_LINKER_FLAGS="-Wl,-dead_strip")
else
  openssl_license=/usr/share/doc/libssl-dev/copyright
  options+=(-DZLIB_USE_STATIC_LIBS=ON
    -DCMAKE_EXE_LINKER_FLAGS="-static-libstdc++ -static-libgcc -Wl,--gc-sections")
fi

if [[ ! -e "$deps/complete" ]]; then
  "$source/deploy/docker/build-deps.sh" --standalone "$deps"
  cp "$openssl_license" "$deps/licenses/openssl.txt"
  touch "$deps/complete"
fi

build="$(mktemp -d)"
trap 'rm -rf -- "$build"' EXIT
cmake -G Ninja -S "$source" -B "$build" -DCMAKE_BUILD_TYPE=Release -DCMAKE_PREFIX_PATH="$deps" "${options[@]}"
cmake --build "$build" --target trawl-index trawl-shard
for program in trawl-index trawl-shard; do
  install -m 755 "$build/$program" "$out/"
  strip "$out/$program"
done

# Whatever else they need would be missing on some machine.
if [[ "$(uname)" == Darwin ]]; then
  needed="$(otool -L "$out/trawl-index" "$out/trawl-shard" | awk '/^\t/ {print $1}' | sort -u)"
  allowed='^(/usr/lib/|/System/Library/)'
else
  needed="$(ldd "$out/trawl-index" "$out/trawl-shard" | awk '/^\t/ {print $1}' | sort -u)"
  allowed='^(linux-vdso|/lib(64)?/ld-linux|lib(c|m|dl|rt|pthread|resolv)\.so)'
fi
if other="$(grep -vE "$allowed" <<<"$needed")"; then
  echo "error: the programs need libraries that not every machine has:" >&2
  echo "$other" >&2
  exit 1
fi
