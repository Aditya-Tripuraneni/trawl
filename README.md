# Trawl

Regular-expression search over large codebases. A C++ engine builds and searches the index; Go services read repositories, spread searches over
shards and replicas, and serve the results.

Trawl finds exactly the lines that a full scan of the indexed files with [RE2](https://github.com/google/re2) would, or says that the answer is
incomplete. The totals count all of them, and the list shows the best matches up to a limit. The answers stay the same when a replica dies, as long as
its shard has another. Binary files, very large files and files with extremely long lines are not indexed;
[`docs/design.md`](docs/design.md#what-it-does-not-do) has the exact limits.

<!-- RESULTS: filled in from bench/results after the final run -->

## Try it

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

Index a repository, then start a shard server and the query server:

```sh
bin/trawl-ingest --repo trawl=. --shards 1 --out data/index
bin/trawl-shard --segment data/index/current/shard-000.seg --listen 127.0.0.1:9000 &
bin/trawl-server --shards 127.0.0.1:9000 --listen 127.0.0.1:8080 &
```

Search from the command line, or open http://127.0.0.1:8080:

```sh
bin/trawl 'func \w+Search'
bin/trawl -i -file '\.cc$' 'posting'
curl 'http://127.0.0.1:8080/api/search?q=kMax%5Cw%2B'
kill %1 %2   # stops both servers
```

If the JSON says `"incomplete": true`, matches may be missing, for example because a shard is down, or counted twice, if the index was just being
replaced. `problems` says why. `trawl` then prints a warning and exits with status 2, even if it found something.

With Docker, two shards with two replicas each:

```sh
bin/trawl-ingest --repo trawl=. --shards 2 --out data/index
docker compose -f deploy/compose.yaml up --build --detach
docker compose -f deploy/compose.yaml kill shard-0-a   # answers stay complete
docker compose -f deploy/compose.yaml down
```

The first build of the images compiles gRPC, which takes a while.

The Kubernetes manifests are in [`deploy/k8s`](deploy/k8s). `bench/rollout/run.sh` starts them in a temporary cluster on your machine, replaces every
server and the index while searches keep coming, and checks each answer.

Everything here, the measurements too, has run on one laptop, and in Kubernetes only in such a temporary cluster with a single node. Nothing has been
tried on several machines or in a cloud.

## How it works

```
git repositories -> trawl-ingest (Go) -> trawl-index (C++) -> segment files
                                                                  |
browser, CLI -> trawl-server (Go) ------ gRPC ------> trawl-shard (C++), N shards x R replicas
```

- **Index.** Compressed lists say which 8 KiB pieces of text contain each trigram. They live in immutable, checksummed, memory-mapped files.
- **Planner.** Turns a regular expression into what every match must contain: trigrams for the index, strings and byte sets for SIMD. What it does not
  understand makes a search slower, never wrong.
- **Matcher.** Finds candidate lines with NEON or AVX2 where it can, and runs RE2 only where that does not settle it.
- **Query server.** Asks one replica of each shard, asks a second one if the first is slow, and works around dead ones. An answer that
  may lack matches says so, and why.

[`docs/design.md`](docs/design.md) explains the design and what it costs.

## Tests

```sh
make test         # C++ and Go tests, then a small cluster whose servers are killed under load; needs Python 3
make sanitize     # the C++ tests with sanitizers; the first time it builds the libraries with them, too, which takes long
bench/run.sh      # the comparison with ripgrep and Zoekt; needs ripgrep
```

The most important test runs random regular expressions through the engine and through a plain RE2 scan, and compares every line.
[`bench/README.md`](bench/README.md) describes how the measurements are made and what they do not show.

## Layout

| Path | Contents |
|---|---|
| `engine/` | The C++ engine, index tool and shard server, with tests, fuzzers and benchmarks |
| `cmd/`, `internal/` | The Go programs: ingester, query server, command line and load generator |
| `proto/` | The gRPC interface between them |
| `bench/` | Comparison with other tools, tail latency, failure and stress tests |
| `deploy/` | Container images, Compose and Kubernetes |

## License

[Apache 2.0](LICENSE)
