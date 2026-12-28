# How Trawl works

Trawl answers regular-expression searches over large codebases. It gives exactly the lines that a full scan with RE2 would give, usually after
reading a small fraction of the text.

```
git repositories -> trawl-ingest (Go) -> trawl-index (C++) -> segment files
                                                                  |
browser, CLI -> trawl-server (Go) ------ gRPC ------> trawl-shard (C++), N shards x R replicas
```

C++ does the work where memory layout and CPU time matter: the index format, planning and matching. Go does the work where waiting for many things at
once matters: reading repositories, fanning out searches, and dealing with slow or dead servers.

## The index

A **segment** is one immutable file that covers one shard. It is memory-mapped. Opening it reads the file once, to check it, and copies nothing. Several
processes on a machine share one copy in memory. Every section has a CRC32C. A damaged or truncated file is refused. The header says which index
build and which shard the file is, however it was copied or mounted.

The index maps every **trigram**, three bytes in a row in lower case, to the places that contain it. A search for `kmalloc` needs text that
contains `kma`, `mal`, `all`, `llo` and `loc`. Intersecting five sorted lists rules out nearly everything.

Those places are **chunks**: runs of whole lines, up to 8 KiB long unless a single line is longer. The first version used files. That was slow, because a few huge files, such
as generated register tables, contain almost every trigram between them and were read from end to end by every search. A match never spans lines, so a
chunk of whole lines can stand on its own.

**Posting lists** are cut into blocks of 128 ids. A block stores the gaps between ids with just as many bits as the largest gap needs. A small table
holds the last id of each block, so that intersecting a short list with a long one can skip most of the long one without decoding it.

## Planning a search

The planner walks the regular expression once and works out three things side by side.

1. **Which trigrams a match must contain**, as an AND/OR query. This is the method Russ Cox described for Google Code Search.
2. **Which strings a match must contain**, such as one of `kmalloc|kzalloc|vmalloc`.
3. **Which byte sets a match must contain in a row.** `[0-9]{4}-[0-9]{2}` has no string to look for, but every match is four digits, a dash and two digits.

One rule keeps this correct: a plan may be too weak, never too strong. Syntax that the planner does not follow gives a plan that rules out nothing. Such a search
is slow, not wrong.

## Matching

Running a regex engine over all remaining text would be the slowest step, so it is avoided where possible. The matcher picks the cheapest of several strategies,
estimating costs from how common each byte is in real source code:

| Strategy | When |
|---|---|
| SIMD search for one string | the pattern is a fixed string, perhaps with word or line boundaries |
| SIMD search for a run of byte sets | any text that fits the run is a match, as in `[A-Z]{20}` |
| SIMD search for strings or byte sets, then RE2 on those lines | every match contains one of them |
| RE2 over the whole chunk | nothing better is known |

The estimate can be wrong for unusual text. If most candidates in a chunk turn out not to match, the matcher switches to plain RE2 for the rest of it.

The vector code uses NEON on ARM and AVX2 on x86. On x86 the program checks for AVX2 when it starts, and has a plain version for CPUs without it.

## Many shards, many copies

Files are assigned to shards by a hash of their name. The query server sends a search to one replica of every shard and merges the best results.

- **Slow replicas.** If a replica takes longer than usual, the server asks another one as well and uses the first answer. A budget limits these backup requests to a
  small share of traffic, so that they cannot add to an overload.
- **Dead replicas.** A failed request is sent to another replica at once. After repeated failures a replica is left alone for a while.
- **Dead shards.** If all replicas of a shard are down, the answer holds what the other shards found and is marked incomplete.
- **Large and small searches together.** A shard divides each search into parts of about a megabyte. Its threads take turns: about every millisecond,
  or when a slower part ends, they go on with the search that has the fewest parts left, and every fourth time with the oldest one, so that large
  searches always get on. One extra thread per shard takes only small searches, so that these need not wait for a part to end; a shard can therefore
  use one CPU more than it has threads for searching. The price is that under overload large searches take longer than in a plain queue, and some of
  them reach their time limit.
- **Patterns that take RE2 very long.** RE2 needs time in proportion to the text and to the size of the compiled pattern, and cannot be interrupted.
  Patterns so complex that a single chunk could take seconds are refused. A line too long for a pattern, which only happens with a large pattern and
  a line of many kilobytes, is left out, and the answer is marked incomplete. So a search ends soon after its time limit, whatever it looks for.
- **Too much traffic.** Each shard has a fixed number of threads and a bounded queue. When the queue is full, it refuses at once rather than letting
  every search become slow. The query server does not count that as a failure, and asks another replica only as often as the budget for backups allows.
- **Wrong files.** Every segment says which shard it is, and of how many. The query server never uses an answer from a server that has another shard
  than it was told, and treats that server as failed until it has the right one.
- **New indexes.** The ingester writes a complete new generation, then moves a symbolic link to it. Shards load it on SIGHUP, while searches that
  are under way finish on the old one.

## How it is tested

- Random regular expressions are run through the engine and through a plain RE2 scan of the same text. The lines have to be the same.
- The same comparison runs on the test suites of other regex engines and on two public collections of regular expressions from real software.
- Every possible truncation and every single damaged byte of a segment has to be detected.
- Fuzzers feed the engine damaged segments and arbitrary patterns, under address and undefined-behaviour sanitizers.
- A system test kills and restarts servers under load and compares the totals of every answer with a full scan.

## What it does not do

- It does not update an index in place. A change means a new generation.
- It searches one commit per repository, not the history.
- A match cannot span lines.
- It leaves out binary files, files over 8 MiB and files with a line over 256 KiB.
- It cannot stop early once it has enough results, because it always reports exact totals. For very common strings, engines that stop early have an advantage.

## Choices and their price

| Choice | Instead of | Price |
|---|---|---|
| Trigrams without positions | Positions for every trigram, as in Zoekt | More candidates to check, for a much smaller index |
| Chunks of 8 KiB | Whole files, or larger chunks | Longer posting lists, for far less text to read. On the Linux kernel, in four shards, the index is 15.8% of the text |
| Whole new generations | Updates in place | A rebuild for every change, but no locks and no half-updated index |
| RE2 | A backtracking engine | No backreferences or lookaround, but no pattern can take exponential time |
