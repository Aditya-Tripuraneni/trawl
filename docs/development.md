# Working on Trawl

## Build

You need CMake, Ninja, a C++20 compiler, Go, gRPC, RE2, Abseil and GoogleTest. On a Mac:

```sh
brew install cmake ninja go grpc re2 abseil googletest
make
```

The packages of Debian 13 and Ubuntu 24.04 are too old for this. There, install Go from [go.dev/dl](https://go.dev/dl/), and let a script build the C++
libraries. That takes a while, mostly for gRPC:

```sh
sudo apt install ca-certificates cmake curl g++ git libc-ares-dev libssl-dev make ninja-build pkg-config python3 zlib1g-dev
deploy/docker/build-deps.sh ~/trawl-deps
export CMAKE_PREFIX_PATH=~/trawl-deps
make
```

The programs are then in `bin/`. Try them on Trawl itself: `bin/trawl 'func \w+Search'`.

## Test

```sh
make test         # C++ and Go tests, then a small cluster whose servers are killed under load; needs Python 3
make sanitize     # the C++ tests with sanitizers; the first time it builds the libraries with them, too, which takes long
bench/run.sh      # the comparison with ripgrep and Zoekt; needs ripgrep
```

The most important test runs random regular expressions through the engine and through a plain RE2 scan, and compares every line.
[`bench/README.md`](../bench/README.md) describes how the measurements are made and what they do not show.

## Where things are

| Path | Contents |
|---|---|
| `engine/` | The C++ engine, index tool and shard server, with tests, fuzzers and benchmarks |
| `cmd/`, `internal/` | The Go programs: command line, ingester, query server and load generator |
| `internal/local/` | Searching the project that you are in: the index in the cache, and the server in the background |
| `internal/agent/` | The tool for coding agents |
| `proto/` | The gRPC interface between Go and C++ |
| `bench/` | Comparison with other tools, tail latency, failure and stress tests |
| `deploy/` | Container images, Compose and Kubernetes |
| `packaging/` | The archives that people download |

[How it works](design.md) explains the design.

## Release

1. In a pull request, move what is under "Unreleased" in [`CHANGELOG.md`](../CHANGELOG.md) to the new version.
2. Tag the merged commit, such as `git tag -s v1.2.3`, and push the tag. GitHub then builds the archives, tries them on several systems, and puts them
   into a draft of a release.
3. Try an archive of the draft with `packaging/test.sh`, write the notes, and publish it.
4. `packaging/formula.sh v1.2.3 checksums.txt` prints the Homebrew formula for the release's `checksums.txt`. It goes into
   [homebrew-tap](https://github.com/Aditya-Tripuraneni/homebrew-tap).
