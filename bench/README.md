# Benchmarks

The comparison can be rerun with one command, which fetches the corpora, builds Trawl, installs Zoekt, measures, and writes to `bench/results/`:

```sh
bench/run.sh          # the Linux kernel
bench/run.sh mix      # the kernel, LLVM, GCC, Kubernetes, Go, Postgres and CPython
bench/run.sh huge     # these and larger ones, such as Chromium and Firefox; takes hours
bench/run.sh small    # Postgres alone, to try it out; not for results
bench/run.sh --clean  # deletes everything the benchmarks put into data/, but not the results
```

`REHEARSAL=1 bench/run.sh` does every step once, with 5 cores for each tool in the comparison, to see on a busy machine that everything works and all
counts agree. Its reports say that
the times are not to be used.

[`results/`](results) has the reports of the last measurements. While `mix` was measured, somebody used the computer for a moment. An earlier run, disturbed
in the same way, agrees: Trawl was 5.21 and 5.25 times as fast as Zoekt in the geometric mean.

It needs `git`, `go`, `ripgrep` and the engine's build dependencies, and some 10 GB of disk for `linux`, and by estimate 30 GB for `mix` or 80 GB for `huge`. Close
other programs first.

`bench/rollout/run.sh` runs on its own, because it needs Docker. `bench/all.sh` runs that and everything else, one part after the other, and waits
before each until the computer is on mains power and idle; it takes hours. Before the first part it checks that Trawl answers every query completely. After half an hour it no longer waits for other
programs, and says so in the log. If the computer sleeps during a part, that part starts again, and no report of the interrupted one is kept. Afterwards `go run ./bench/summary --write docs/results.md` puts the latest results into
[`docs/results.md`](../docs/results.md). It refuses results of a rehearsal, of different versions of Trawl, or of one with uncommitted changes.

| Program | What it does |
|---|---|
| `compare` | Latency, throughput, index size and build time of Trawl, Zoekt and ripgrep on the same files |
| `tail` | p50, p99 and p99.9 while one replica has hiccups, with backup requests off and on |
| `failover` | Kills servers under load and checks every answer. Also the system test: `make test-system` |
| `rollout/run.sh` | In a temporary Kubernetes cluster on this machine: replaces all servers, evicts them, replaces the index, goes back to the one before, and replaces it twice in a row. Checks that no search fails or is wrong meanwhile, and that an answer from two versions of the index says so |
| `stress` | Overload, clients that hang up, index changes and random kills, with every answer checked |
| `regress` | Counts what every query makes the engine do on Postgres. Fails if a count is more than 2% above `regress/baseline.json`, or if the files or lines found differ at all. Runs in CI |

## Corpora

`corpora.tsv` pins each repository to a tag and the commit it must point at. Searched are the files that `trawl-ingest` indexes: regular files of
up to 8 MiB without a NUL byte or a line of more than 256 KiB. In the kernel this leaves out 18 of 96,007: 11 generated register headers of the
amdgpu driver, which are too large and make up 158 MB, 5 binary files, and 2 with a longer line. Every report says how many were left out.

The indexes for `huge` would not fit into memory together. There, unlike for the others, one tool is measured after the other and its data is deleted
before the next one starts, ripgrep runs every query only once, there is one round to fill the caches instead of two, and a search of Trawl or Zoekt
is given up after 60 seconds. The report shows such a search as `> 60000` and counts it as 60 seconds, which flatters the tool that was given up on.
ripgrep has no limit, because Trawl is checked against its counts, except for queries that Trawl gave up on. The random order is only within a tool.

## Queries

`queries.jsonl` has 86 queries in 9 groups. They were written before Trawl had answered a single query, from what people reading C and systems code look
for: function names, error codes, macros, comments, call patterns. They have not been changed because of a result.

| Group | Rule |
|---|---|
| `rare-literal` | plain text on at most 100 lines of the kernel |
| `common-literal` | plain text on 1,000 to 30,000 lines |
| `very-common-literal` | plain text on more than 250,000 lines |
| `regex-with-literal` | a regular expression that requires some fixed text |
| `alternation` | several words, any of which will do |
| `case-insensitive` | words and simple expressions in any case |
| `class-heavy-regex` | mostly character classes, with little or no fixed text |
| `no-usable-trigram` | nothing for a trigram index to look up: a full scan for everyone |
| `no-match` | found nowhere in the kernel, though parts of some are common |

`class-heavy-regex` and `no-usable-trigram` are there because they are hard for Trawl. Only ripgrep was used to check that patterns are valid and in the right group.
That moved two: `MODULE_ALIAS("tcp_`, thought to be rare, has no match, and `qwertyuiopasdfgh`, thought to have none, has one. Both were
replaced before Trawl was run.

Patterns use only syntax that RE2, Go (Zoekt) and Rust (ripgrep) read the same way. That excludes `\w`, `\d`, `\s` and `\b`, which cover Unicode
in ripgrep and only ASCII in RE2, so the queries spell out classes such as `[A-Za-z0-9_]`.

`queries-ripgrep.jsonl` is a second set, chosen by others: the `linux_*` cases of ripgrep's own benchmark suite,
[`benchsuite/benchsuite`](https://github.com/BurntSushi/ripgrep/blob/669cb4c755db20b26c3af3d923c042ae224c7496/benchsuite/benchsuite) at version 16.0.0
(commit `669cb4c755db`). `run.sh` measures it for the kernel, in a report of its own. Differences from the suite:

- `linux_literal_default` is left out. It searches for the same text as `linux_literal`, with other output options.
- `linux_word` uses `\b` in place of the flag `-w`.
- `linux_unicode_word` and `linux_no_literal` are the suite's ASCII variants, with `\w` and `\s` written as classes, because RE2 has no Unicode `\w`.
  With ripgrep on this kernel, the rewritten patterns match exactly as often as the originals.
- The suite searches a built kernel tree of another version, and lets ripgrep skip ignored files. Its published times therefore cannot be compared
  with these.

## How the comparison is made fair

- **Same files.** `trawl-ingest --export` writes exactly the files it indexes, and the other two read those. The runner checks the number of files in
  each index. (The kernel has 13 pairs of files whose names differ only in case. On a Mac, one of each pair is exported under another name.)
- **Same answers.** The runner counts matching lines and files with Trawl and with ripgrep for every query. If any count differs, it lists the
  queries and writes no results.
- **Same time.** One search at a time, on all cores, in a new random order every round, after two unmeasured rounds that fill the caches. Latency is
  what a client on the same machine sees, up to the last byte of the reply.
- **Same cores.** All of the machine's cores, for each tool. With `--cores N` for fewer, as in a rehearsal, this is not exact: Zoekt runs on at most N
  cores and ripgrep has N threads, but Trawl is limited only by its number of threads. Each shard gets N divided by the number of shards, rounded up,
  and one more for small searches. With 5 cores and 4 shards that makes 12 threads, so Trawl can use more cores than the others.
- **All results.** Every group and query is in the report, and it names the groups in which Trawl is not the fastest.

**ripgrep** has no index and reads every file, so against it the claim is "indexed search versus full scan", nothing more. It runs as one process
per query, startup included, which the report gives separately. It gets a thread per core, since that was slightly faster here for the query we tried (by itself it would use
at most 12), and `--no-ignore --hidden --text --encoding=none`, so that it searches every file as it is. It only counts matches (`--count`), because
printing them all would be work that the servers do not have to do. These are its times on macOS; on Linux they may be lower.

**Zoekt** runs as its web server with the JSON API and returns at most 50 files and 500 matches in all. Trawl returns at most 50 files with 10 lines
each. Zoekt's limits on file size and number of trigrams are raised so that it does not leave out files that the others search. Symbol indexing is off,
since it is not compared. It is measured in two ways:

- *Zoekt* examines every candidate file, so its totals are exact, like Trawl's.
- *Zoekt, stopping early* uses its default limits, the way it is normally used: it stops when it has enough matches. That is a real advantage of its
  design for common strings, and Trawl does not offer it.

Zoekt's regular expressions come from a fork of Go's `regexp`, its default. It can also be built with RE2, which its documentation calls
experimental. In Zoekt a negated class such as `[^)]` also matches a line break, so for a few patterns it finds a little more; the report lists them.

## What the numbers do not show

- All servers and the client share one machine, so there is no network, and with several replicas they compete for the same cores.
- Percentiles are over the runs of all queries of a group. With 20 runs of 10 queries, p99 is the third-worst of 200, so it says less than p50.
  `run.sh` does only 5 runs on `mix` and 3 on `huge`, because the slow patterns take ripgrep and Zoekt many seconds each. There, p99 is the
  slowest search.
- `tail` slows a replica artificially: it holds up 5% of its searches for 200 ms. Real hiccups are less regular. The share is chosen so that backups
  can help. Trawl sends one when a shard takes longer than 95% of its recent searches did, and half of a shard's searches go to the slow replica. If
  more than a tenth of those were held up, that limit would itself become the delay. So `tail` shows what backups do about a replica with hiccups, not
  about one that is slow most of the time.
- In `tail`, 16 replicas, the query server and the load generator share one machine, and one search uses up to 16 threads. At 100 searches a second they
  overlapped so often that the load generator sent 1% of them 2 to 3 ms late, so `tail` sends 50, with which that is less than 0.1 ms. A run in which it is
  more than 1 ms does not count. That was the only reason for the choice.
- The engine looks for the rarest bytes of a pattern first. Which bytes are rare it takes from a fixed table, made from samples of the 20
  repositories that only `huge` contains. For the other corpora it is therefore neutral, for `huge` it is not. The table affects the speed, never
  the results.
- A laptop slows down when it gets hot. The random order spreads that over all three tools, but does not remove it.
