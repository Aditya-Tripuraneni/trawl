#!/usr/bin/env bash
# Builds Trawl's C++ dependencies with a sanitizer, so that its reports about
# Trawl can be believed.
#
# With libraries that are not instrumented, the address sanitizer reports
# overflows that are none (GoogleTest grows a vector and does not tell it), the
# thread sanitizer does not see the locks inside gRPC and Abseil, and Abseil's
# hash tables have another layout with sanitizers than without.
#
# usage: build_sanitized_deps.sh address,undefined|thread PREFIX [JOBS] [core|all]
#
#   core  Abseil, RE2 and GoogleTest: enough for core_tests and the fuzzers
#   all   also Protobuf and gRPC, for server_tests and trawl-shard (default)
#
# Then: cmake -B build-tsan -DTRAWL_SANITIZE=thread -DCMAKE_PREFIX_PATH=PREFIX
#
# With Clang on Linux for Arm, the undefined behaviour sanitizer needs a function
# that libgcc does not have. Set this for the libraries and for Trawl:
#   export LDFLAGS="--rtlib=compiler-rt --unwindlib=libgcc"
#
# OpenSSL, c-ares and zlib are still taken from the system; no test uses them.
# The versions are those that Homebrew had when this was written.
set -euo pipefail

sanitizer="${1:?usage: $0 address,undefined|thread PREFIX [JOBS] [core|all]}"
prefix="${2:?missing PREFIX}"
jobs="${3:-4}"
which="${4:-all}"
mkdir -p "$prefix/src"
prefix="$(cd "$prefix" && pwd)"

# get NAME URL SHA256: unpacks a source archive into $prefix/src/NAME
get() {
  [[ ! -f "$prefix/src/$1.done" ]] || return 0
  local file="$prefix/src/$1.tar.gz"
  [[ -f "$file" ]] || curl --fail --silent --show-error --location --retry 3 --output "$file" "$2"
  if ! echo "$3  $file" | shasum -a 256 --check --status; then
    echo "error: $2 does not have the expected checksum" >&2
    exit 1
  fi
  rm -rf "$prefix/src/$1"
  mkdir "$prefix/src/$1"
  tar -xzf "$file" -C "$prefix/src/$1" --strip-components=1
}

# build NAME [CMAKE_ARGS...]
build() {
  local name="$1"
  shift
  if [[ -f "$prefix/src/$name.done" ]]; then
    echo "ok      $name"
    return
  fi
  echo "building $name"
  # Not in src/$name/build: gRPC has a file BUILD, which on a Mac is the same.
  # --fresh, because a build that was interrupted may have had other settings.
  cmake --fresh -G Ninja -S "$prefix/src/$name" -B "$prefix/build/$name" -DCMAKE_BUILD_TYPE=RelWithDebInfo \
    -DCMAKE_CXX_STANDARD=20 -DCMAKE_INSTALL_PREFIX="$prefix" -DCMAKE_PREFIX_PATH="$prefix" \
    -DCMAKE_C_FLAGS="$flags" -DCMAKE_CXX_FLAGS="$flags" -DBUILD_SHARED_LIBS=OFF -DBUILD_TESTING=OFF "$@" \
    >"$prefix/src/$name.log" 2>&1 || { tail -30 "$prefix/src/$name.log" >&2; exit 1; }
  ninja -C "$prefix/build/$name" -j "$jobs" install >>"$prefix/src/$name.log" 2>&1 ||
    { grep -E 'error|FAILED' "$prefix/src/$name.log" | head -30 >&2; exit 1; }
  # Everything that is needed is installed, and gRPC's alone has gigabytes.
  rm -rf "$prefix/build/$name"
  touch "$prefix/src/$name.done"
}

flags="-fsanitize=$sanitizer -fno-omit-frame-pointer -g1"

get abseil https://github.com/abseil/abseil-cpp/archive/refs/tags/20260817.0.tar.gz \
  f7e05179df39c45434cad433f5783840bb3788ef322976f9138bc6b72b3a107d
get re2 https://github.com/google/re2/releases/download/2026-12-08/re2-2026-12-08.tar.gz \
  d1f900f69d85bf46f5c3245b447d19f1830cc0d965bc8a5554545489d5244e0e
get googletest https://github.com/google/googletest/archive/refs/tags/v1.18.0.tar.gz \
  6e3191c1455468b3fc35a417fb565c1c5071aee1b7e7f85e30cf48a98d37d8b5
build abseil -DABSL_PROPAGATE_CXX_STD=ON -DABSL_ENABLE_INSTALL=ON
build re2 -DRE2_BUILD_TESTING=OFF
build googletest
[[ "$which" == all ]] || exit 0

get protobuf https://github.com/protocolbuffers/protobuf/releases/download/v37.1/protobuf-37.1.tar.gz \
  860ce50b453364b758cec7edd13d9adbb999e00eca5a535bc5bbe5c0d2e7cb61
build protobuf -Dprotobuf_BUILD_TESTS=OFF -Dprotobuf_LOCAL_DEPENDENCIES_ONLY=ON
get grpc https://github.com/grpc/grpc/archive/refs/tags/v1.86.1.tar.gz \
  b53ea98ecd8f5faeb0243aa51e9890ebe2e3350c7c1fbb32b5704cea08d95f29
if [[ ! -f "$prefix/src/grpc.done" ]]; then
  # Makes gRPC build with OpenSSL 4.
  patch="$prefix/src/grpc-openssl4.patch"
  curl --fail --silent --show-error --location --output "$patch" \
    "https://github.com/grpc/grpc/commit/a4ce13edd2440357ed5e2bb1b01a8101252564eb.patch?full_index=1"
  echo "bb69e2e95121e1c1fde93049b647ef4b0f1a1c813606deb10f615d425d5f0c45  $patch" | shasum -a 256 --check --status
  patch -d "$prefix/src/grpc" -p1 --silent <"$patch"
  # A git submodule, which the archive leaves out.
  get grpc-proto https://github.com/grpc/grpc-proto/archive/dd549fc4ed04b60b0fdd3866b82ef0a7c87c6e4f.tar.gz \
    6aaa807572edfe307eaddc15161ce684d02d054e3fca36b38993efc85575ddfa
  mkdir -p "$prefix/src/grpc/third_party/grpc-proto"
  cp -R "$prefix/src/grpc-proto/." "$prefix/src/grpc/third_party/grpc-proto/"
fi
build grpc -DgRPC_INSTALL=ON -DgRPC_BUILD_TESTS=OFF -DgRPC_BUILD_CSHARP_EXT=OFF \
  -DgRPC_ABSL_PROVIDER=package -DgRPC_CARES_PROVIDER=package -DgRPC_PROTOBUF_PROVIDER=package \
  -DgRPC_SSL_PROVIDER=package -DgRPC_ZLIB_PROVIDER=package -DgRPC_RE2_PROVIDER=package
echo "done: use -DCMAKE_PREFIX_PATH=$prefix"
