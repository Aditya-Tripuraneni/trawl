#!/usr/bin/env bash
# Builds the C++ libraries Trawl needs, at pinned versions, as static libraries
# under PREFIX. Used by the Dockerfile and by the workflows, so that all compile
# against the same code.
#
# Why not distro packages: Debian 13 and Ubuntu 24.04 ship Protobuf 3.21 and
# gRPC 1.51 (2022), and Ubuntu 24.04's Abseil has no crc32c library.
#
# Needs: a C++20 compiler, cmake, ninja, curl, and the development packages of
# OpenSSL, c-ares and zlib, which do come from the distro so that they get its
# security updates.
#
# usage: build-deps.sh [--standalone] PREFIX
#
# --standalone builds c-ares, too, for programs that run on machines without any
# of these packages; see packaging/build-engine.sh.
#
# PREFIX/licenses gets the licence of each library.
#
# Then: export CMAKE_PREFIX_PATH=PREFIX. CMAKE_BUILD_PARALLEL_LEVEL says how many
# compilers run at once; by default, on Linux, as many as there is memory for.
set -euo pipefail

standalone=
if [[ "${1:-}" == --standalone ]]; then
  standalone=yes
  shift
fi
if [[ $# -ne 1 ]]; then
  echo "usage: $0 [--standalone] PREFIX" >&2
  exit 2
fi
prefix="$1"
mkdir -p "$prefix/licenses"
prefix="$(cd "$prefix" && pwd)"
if [[ -z "${CMAKE_BUILD_PARALLEL_LEVEL:-}" && -r /proc/meminfo ]]; then
  CMAKE_BUILD_PARALLEL_LEVEL="$("$(dirname "$0")/jobs.sh")"
  export CMAKE_BUILD_PARALLEL_LEVEL
fi

work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT

fetch() { # name url sha256
  local tarball="$work/$1.tar.gz"
  curl --fail --silent --show-error --location --retry 5 --retry-all-errors \
    --output "$tarball" "$2"
  if command -v sha256sum >/dev/null; then
    echo "$3  $tarball" | sha256sum --check --quiet -
  else
    echo "$3  $tarball" | shasum -a 256 --check --quiet -
  fi
  mkdir -p "$work/$1"
  tar -xzf "$tarball" -C "$work/$1" --strip-components=1
  rm -- "$tarball"
}

build() { # name [cmake options...]
  local name="$1"
  shift
  echo "== $name"
  # Everything uses C++20: Abseil's types change with the language version, and
  # mixing versions gives link errors.
  cmake -G Ninja -S "$work/$name" -B "$work/$name-build" -Wno-dev \
    -DCMAKE_BUILD_TYPE=Release \
    -DCMAKE_CXX_STANDARD=20 -DCMAKE_CXX_STANDARD_REQUIRED=ON -DCMAKE_CXX_EXTENSIONS=OFF \
    -DCMAKE_POSITION_INDEPENDENT_CODE=ON -DBUILD_SHARED_LIBS=OFF \
    -DCMAKE_PREFIX_PATH="$prefix" -DCMAKE_INSTALL_PREFIX="$prefix" \
    -DCMAKE_INSTALL_LIBDIR=lib "$@"
  cmake --build "$work/$name-build"
  cmake --install "$work/$name-build" >/dev/null
  cat "$work/$name"/LICENSE* >"$prefix/licenses/$name.txt"
  rm -rf -- "${work:?}/$name-build"
}

fetch googletest https://github.com/google/googletest/releases/download/v1.18.0/googletest-1.18.0.tar.gz \
  6e3191c1455468b3fc35a417fb565c1c5071aee1b7e7f85e30cf48a98d37d8b5
build googletest

fetch abseil https://github.com/abseil/abseil-cpp/archive/refs/tags/20260817.0.tar.gz \
  f7e05179df39c45434cad433f5783840bb3788ef322976f9138bc6b72b3a107d
build abseil -DABSL_ENABLE_INSTALL=ON -DABSL_PROPAGATE_CXX_STD=ON

fetch re2 https://github.com/google/re2/releases/download/2026-12-08/re2-2026-12-08.tar.gz \
  d1f900f69d85bf46f5c3245b447d19f1830cc0d965bc8a5554545489d5244e0e
build re2 -DRE2_BUILD_TESTING=OFF

if [[ -n "$standalone" ]]; then
  fetch c-ares https://github.com/c-ares/c-ares/releases/download/v1.34.9/c-ares-1.34.9.tar.gz \
    9364b70a12eb59a06830fb488d9357f90100dff0d98b23ea3593a183d43e6f2f
  build c-ares -DCARES_STATIC=ON -DCARES_SHARED=OFF -DCARES_BUILD_TOOLS=OFF
fi

fetch protobuf https://github.com/protocolbuffers/protobuf/releases/download/v37.1/protobuf-37.1.tar.gz \
  860ce50b453364b758cec7edd13d9adbb999e00eca5a535bc5bbe5c0d2e7cb61
build protobuf -Dprotobuf_BUILD_TESTS=OFF -Dprotobuf_LOCAL_DEPENDENCIES_ONLY=ON

fetch grpc https://github.com/grpc/grpc/archive/refs/tags/v1.86.1.tar.gz \
  b53ea98ecd8f5faeb0243aa51e9890ebe2e3350c7c1fbb32b5704cea08d95f29
# A submodule, which GitHub's release archive leaves out.
rm -rf -- "$work/grpc/third_party/grpc-proto"
fetch grpc-proto https://github.com/grpc/grpc-proto/archive/dd549fc4ed04b60b0fdd3866b82ef0a7c87c6e4f.tar.gz \
  6aaa807572edfe307eaddc15161ce684d02d054e3fca36b38993efc85575ddfa
mv -- "$work/grpc-proto" "$work/grpc/third_party/grpc-proto"
build grpc -DgRPC_INSTALL=ON -DgRPC_BUILD_TESTS=OFF \
  -DgRPC_ABSL_PROVIDER=package -DgRPC_CARES_PROVIDER=package \
  -DgRPC_PROTOBUF_PROVIDER=package -DgRPC_RE2_PROVIDER=package \
  -DgRPC_SSL_PROVIDER=package -DgRPC_ZLIB_PROVIDER=package \
  -DgRPC_BUILD_GRPC_CSHARP_PLUGIN=OFF -DgRPC_BUILD_GRPC_NODE_PLUGIN=OFF \
  -DgRPC_BUILD_GRPC_OBJECTIVE_C_PLUGIN=OFF -DgRPC_BUILD_GRPC_PHP_PLUGIN=OFF \
  -DgRPC_BUILD_GRPC_PYTHON_PLUGIN=OFF -DgRPC_BUILD_GRPC_RUBY_PLUGIN=OFF

echo "installed under $prefix"
