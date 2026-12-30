# Trawl

Regular-expression search over large codebases. A C++ engine builds and searches the index; Go services read repositories, spread searches over
shards and replicas, and serve the results.

Trawl finds exactly the lines that a full scan of the indexed files with [RE2](https://github.com/google/re2) would, or says that the answer is
incomplete. The totals count all of them, and the list shows the best matches up to a limit. The answers stay the same when a replica dies, as long as
its shard has another. Binary files, very large files and files with extremely long lines are not indexed;
[`docs/design.md`](docs/design.md#what-it-does-not-do) has the exact limits.

<!-- RESULTS: written by bench/summary; do not edit -->
## Results

Searching linux v7.3.11 (95,989 files, 1.48 GB) on an Apple M5 Pro with 15 cores and 48 GB of memory, with Trawl af3e4d34aabc in 4 shards, Zoekt 5405482efa87 and ripgrep 16.0.0, one search at a time, 20 runs of each of 86 queries:

| Queries | For example | Trawl | Zoekt | Zoekt, stopping early | ripgrep |
|---|---|--:|--:|--:|--:|
| rare literal | `tcp_v4_syn_recv_sock` | 0.63 / 1.26 | **0.46** / 3.70 | 0.49 / 4.11 | 802 / 866 |
| common literal | `spin_lock_irqsave` | **1.73** / 3.23 | 3.24 / 10.6 | 1.05 / 2.76 | 803 / 850 |
| very common literal | `return` | **9.49** / 17.9 | 92.6 / 327 | 0.99 / 3.68 | 813 / 882 |
| regex with literal | `static int [a-z0-9_]+_probe\(` | **2.56** / 8.99 | 23.5 / 1,518 | 6.02 / 1,517 | 805 / 883 |
| alternation | `kmalloc\|kzalloc\|kcalloc\|vmalloc` | **2.40** / 13.5 | 2.97 / 48.9 | 1.46 / 3.47 | 808 / 864 |
| case insensitive | `deadlock` | **1.51** / 3.03 | 2.17 / 87.6 | 1.33 / 37.6 | 807 / 865 |
| class heavy regex | `[a-z]+_[a-z]+_[a-z]+_lock\(` | **19.7** / 57.4 | 2,043 / 5,519 | 1,052 / 2,627 | 817 / 889 |
| no usable trigram | `if` | **22.0** / 198 | 1,653 / 3,078 | 692 / 2,828 | 834 / 954 |
| no match | `spin_lock_irqsave_and_dance` | 0.61 / 4.04 | **0.36** / 2,011 | 0.41 / 2,048 | 803 / 874 |

Milliseconds, median / 99th percentile. The lowest median among the tools that count every match is bold; Zoekt normally stops when it has enough. Trawl is not the fastest for: rare literal, no match.

Over all queries the median is 2.33 ms for Trawl, 5.75 ms for Zoekt, 1.33 ms for Zoekt, stopping early, and 806 ms for ripgrep. Where both count every match, Trawl is faster than Zoekt on 68 of 86, and 5.0 times as fast in the geometric mean. Zoekt, stopping early, is faster than Trawl on 44.

Trawl's index takes 1.72 GB and was built in 2.3 s, Zoekt's 3.89 GB and 83.6 s; both contain the text. ripgrep has none and reads every file.

Searching [27 repositories](bench/corpora.tsv) (3,208,453 files, 24.35 GB) on an Apple M5 Pro with 15 cores and 48 GB of memory, with Trawl af3e4d34aabc in 4 shards, Zoekt 5405482efa87 and ripgrep 16.0.0, one search at a time, 3 runs of each of 86 queries:

| Queries | For example | Trawl | Zoekt | Zoekt, stopping early | ripgrep |
|---|---|--:|--:|--:|--:|
| rare literal | `tcp_v4_syn_recv_sock` | **0.57** / 3.18 | 1.43 / 17.0 | 1.75 / 19.6 | 49,344 / 49,638 |
| common literal | `spin_lock_irqsave` | **2.00** / 4.82 | 3.59 / 7.67 | 1.75 / 4.37 | 49,465 / 50,734 |
| very common literal | `return` | **92.7** / 217 | 476 / 1,301 | 5.98 / 10.8 | 49,963 / 50,433 |
| regex with literal | `static int [a-z0-9_]+_probe\(` | **3.98** / 14.8 | 31.1 / 1,477 | 9.80 / 1,384 | 49,385 / 50,266 |
| alternation | `kmalloc\|kzalloc\|kcalloc\|vmalloc` | 9.66 / 125 | **6.52** / 108 | 5.52 / 13.2 | 49,449 / 52,231 |
| case insensitive | `deadlock` | **5.55** / 34.0 | 7.04 / 159 | 6.49 / 124 | 49,619 / 51,737 |
| class heavy regex | `[a-z]+_[a-z]+_[a-z]+_lock\(` | **309** / 1,885 | 31,894 / 41,365 | 5,636 / 37,210 | 49,754 / 51,659 |
| no usable trigram | `if` | **344** / 3,261 | 27,519 / 42,084 | 1,684 / 32,758 | 50,593 / 51,505 |
| no match | `spin_lock_irqsave_and_dance` | **0.65** / 24.3 | 0.74 / 29,363 | 1.24 / 29,328 | 49,289 / 50,368 |

Milliseconds, median / 99th percentile. The lowest median among the tools that count every match is bold; Zoekt normally stops when it has enough. Trawl is not the fastest for: alternation.

Over all queries the median is 5.48 ms for Trawl, 16.5 ms for Zoekt, 5.94 ms for Zoekt, stopping early, and 49,582 ms for ripgrep. Where both count every match, Trawl is faster than Zoekt on 77 of 86, and 5.0 times as fast in the geometric mean. Zoekt, stopping early, is faster than Trawl on 29.

Trawl's index takes 28.95 GB and was built in 74.2 s, Zoekt's 66.02 GB and 683.4 s; both contain the text. ripgrep has none and reads every file. One tool was measured after the other, each with the machine for itself. Zoekt's index: 66.02 GB, too much for the 48 GB of memory to keep all of it cached.

One of the 2 replicas of a shard holds up 5% of its searches for 200 ms (8 shards, 50 searches per second):

| Slow replica | Backup requests | Median | 99% | 99.9% | Extra requests |
|---|---|--:|--:|--:|--:|
| no | no | 3.91 | 32.8 | 37.9 | 0.0% |
| no | yes | 4.00 | 33.7 | 38.9 | 5.1% |
| yes | no | 3.99 | 206 | 218 | 0.0% |
| yes | yes | 4.07 | 33.4 | 39.0 | 5.3% |

Milliseconds from when each search was due; each number is the median of 3 runs.

While a Kubernetes cluster restarted every server, evicted them all (as draining a node does), switched to a new index, went back to the previous index and switched to a new index twice in a row, 32,600 searches were sent: 0 failed, 0 were incomplete, and 0 were wrong. 0 combined two versions of the index, and said so.

[`bench/README.md`](bench/README.md) says how all this is measured, and what it does not show.
<!-- END OF RESULTS -->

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

Then search the git project that you are in, here Trawl's own code:

```sh
bin/trawl 'func \w+Search'
bin/trawl -i -file '\.cc$' 'posting'
```

There is nothing to set up. The first search builds an index of the last commit and leaves a server in the background, which follows new commits and
stops after 30 minutes without a search. Files that changed since the commit are searched as they were then, and `trawl` says which ones they are.
`trawl -status` lists the indexes, and `trawl -clear` deletes them.

### As a cluster

The same programs can serve many repositories to many people. Index a repository, then start a shard server and the query server:

```sh
bin/trawl-ingest --repo trawl=. --shards 1 --out data/index
bin/trawl-shard --segment data/index/current/shard-000.seg --listen 127.0.0.1:9000 &
bin/trawl-server --shards 127.0.0.1:9000 --listen 127.0.0.1:8080 &
```

Search from the command line, or open http://127.0.0.1:8080:

```sh
bin/trawl -server http://127.0.0.1:8080 'func \w+Search'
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
