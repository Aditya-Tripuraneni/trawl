# How Trawl works

Trawl answers regular-expression searches over large codebases. It gives exactly the lines that a full scan with RE2 would give, or marks the
answer as incomplete. On the Postgres sources, 49 of the 86 benchmark queries read less than 1% of the text, and 14 read half of it or more.

```
git repositories -> trawl-ingest (Go) -> trawl-index (C++) -> segment files
                                                                  |
browser, CLI -> trawl-server (Go) ------ gRPC ------> trawl-shard (C++), N shards x R replicas
```

C++ does the work where memory layout and CPU time matter: the index format, planning and matching. Go does the work where waiting for many things at
once matters: reading repositories, fanning out searches, and dealing with slow or dead servers.

## The index

A **segment** is one immutable file that covers one shard. It is memory-mapped. Opening it reads the file once, to check it, and copies nothing. Processes
that open the same file share one copy in memory. Every section has a CRC32C. A damaged or truncated file is refused. The header says which index
build and which shard the file is, however it was copied or mounted.

Opening also decodes every list in the index, because a list with an error would otherwise make searches miss lines without a word. For a segment of 235 MB,
one eighth of the Linux kernel, that adds 23 ms to a start that takes 86 ms if the file is in memory and 436 ms if it is on disk.

The index maps every **trigram**, three bytes in a row in lower case, to the places that contain it. A search for `kmalloc` needs text that
contains `kma`, `mal`, `all`, `llo` and `loc`. Intersecting the five sorted lists leaves only the places that contain all five.

Those places are **chunks**: runs of whole lines, up to 8 KiB long unless a single line is longer. Whole files would be simpler, but a few huge ones, such
as generated register tables, contain almost every trigram between them, and every search would read them from end to end. A match never spans lines, so a
chunk of whole lines can stand on its own.

**Posting lists** are cut into blocks of 128 ids. A block stores the gaps between ids with just as many bits as the largest gap needs. A small table
holds the last id of each block, so that intersecting a short list with a long one can skip most of the long one without decoding it.

## Planning a search

The planner walks the regular expression once and works out three things side by side.

1. **Which trigrams a match must contain**, as an AND/OR query. This is the method Russ Cox described for Google Code Search.
2. **Which strings a match must contain**, such as one of `kmalloc|kzalloc|vmalloc`.
3. **Which byte sets a match must contain in a row.** `[0-9]{4}-[0-9]{2}` has no string to look for, but every match is four digits, a dash and two digits.

One rule keeps this correct: a plan may be too weak, never too strong. Syntax that the planner does not follow gives a plan that rules out nothing.
Such a search is slow, not wrong.

## Matching

Running a regex engine over all remaining text would be the slowest step, so it is avoided where possible. The matcher looks for strings or byte sets
whenever the pattern has any, and picks the cheapest way by how common each byte is in real source code:

| Strategy | When |
|---|---|
| SIMD search for one string | the pattern is a fixed string, perhaps with word or line boundaries |
| SIMD search for a run of byte sets | any text that fits the run is a match, as in `[A-Z]{20}` |
| SIMD search for strings or byte sets, then RE2 on those lines | every match contains one of them |
| RE2 over the whole chunk | there is no string or byte set to look for |

The estimate can be wrong for unusual text. If a chunk has so many false candidates that RE2 alone would be quicker, the matcher switches to plain
RE2 for the rest of it.

The vector code uses NEON on ARM and AVX2 on x86. On x86 the program checks for AVX2 when it starts, and has plain versions of most of it for CPUs
without it.

## One project on one machine

`trawl` without `-server` searches the project that it is started in. It finds the top directory of the project, and asks a server that belongs to that
project over a Unix socket in the user's cache directory. If there is none, it starts one, which is the same program with another option. Several
that start at once settle by a file lock which of them stays.

- **The same parts as in a cluster.** The server builds an index in up to four shards with the ingester's code, starts a `trawl-shard` for each, and
  answers with the query server's code. So all that is tested for a cluster also holds here.
- **New commits.** Before each search, the server asks git for the current commit. If it is not the one in the index, it builds a new one, starts new
  shards on it, and changes over. The search waits for this, because an answer from an old commit would be wrong without anyone noticing. Afterwards
  the server asks git again, in case there was another commit in the meantime.
- **Changed files.** Once for each search, git is asked which files differ from the commit. This does not change the answer, which only names them.
  Finding files that git does not know can take seconds, so it is given up after a tenth of a second, and the answer says that.
- **Nothing left behind.** The server stops after 30 minutes without a search. A `trawl-shard` stops when its standard input ends, which the system sees to if
  the server is killed. An index that was not used for 30 days is deleted when a server for any project starts.
- **Updates.** The name of a project's directory depends on the installed programs too. So two versions can be used at the same time without getting in
  each other's way, and an update starts with a new index. The one of the old version is deleted after a day without use.
- **Who can read it.** The directory with the index and the sockets is open only to the user. Trawl refuses a cache directory that others can write to,
  because they could put a socket of their own there.

A coding agent starts `trawl -mcp`, which goes the same way and writes the answer for a reader that pays for every word.

The price of asking git each time is about 20 ms for a search in a small project, and 0.2 s in one with 96,000 files, most of the time that such a search takes.

## Many shards, many copies

Files are assigned to shards by a hash of their name. The query server sends a search to one replica of every shard and merges the best results.

- **Slow replicas.** If a replica takes longer than usual, the server asks another one as well and uses the first answer. "Usual" is the 95th percentile
  of recent searches. A budget limits these backup requests to 10% of traffic, so that they cannot add much to an overload; a burst of ten and two per
  second come on top for each shard. A replica that stalls now and then thus costs a search only the usual time twice. If more than 10% of all
  searches stall, there are not enough backups for them. The server then waits longer before it asks another replica, so that the slowest searches get
  the backups, and the others take as long as the stall.
- **Dead replicas.** A failed request is sent to another replica at once. After repeated failures a replica is left alone for a while. A
  replica that hangs gives no errors, because each time a backup answers in its place. It is therefore treated as failed if it has not answered anything
  for 3 seconds.
- **Dead shards.** If all replicas of a shard are down, the answer holds what the other shards found and is marked incomplete.
- **Large and small searches together.** A shard divides each search into parts of about a megabyte. Its threads take turns: about every millisecond,
  or when a slower part ends, they go on with the search that has the fewest parts left, and every fourth time with the oldest one, so that large
  searches always get on. One extra thread per shard takes only small searches, so that these need not wait for a part to end; a shard can therefore
  use one CPU more than it has threads for searching. The price is that under overload large searches take longer than in a plain queue, and can
  reach their time limit.
- **Patterns that take RE2 very long.** RE2 needs time in proportion to the text and to the size of the compiled pattern, and cannot be interrupted.
  Patterns and filters so complex that a single chunk could take about a second are refused. If a line is so long that a large pattern could take that
  long for it, RE2 gets it in pieces, and the time limit is checked between them. This bounds how far a search can run past its time limit. The pieces
  overlap by the length of the longest match, so nothing is missed. If a match can have any length, or the pattern is larger still, they overlap by
  half. A line in which no piece has a match is then left out, and the answer is marked incomplete. An example is `^.{200,}$` with a line of over 80
  KiB, which only the whole line matches. `^.{200}` finds all of these lines.
- **A slow case that is still open.** On 3.3 MB of very long lines, `(.{1,1000}$)` takes 62 seconds. RE2 may use 8 MiB for such a pattern, which seems to be
  too little for its fast method: with 64 MiB, RE2 alone takes 0.08 seconds. Trawl is also about three times slower than RE2 under the same
  conditions, which is not explained yet.
- **Too much traffic.** Each shard has a fixed number of threads and a bounded queue. When the queue is full, it refuses at once rather than letting
  every search become slow. The query server does not count that as a failure, and asks another replica only as often as the budget for backups allows.
- **Large answers.** A search can ask for up to 1000 lines each of 1000 files, and the query server holds what all shards send until it has merged it.
  Without a limit, five such searches at once took more than 512 MiB. So a shard sends no more lines after about 2 MiB, counted as they lie in the
  memory of the query server. Of the searches that ask for more than 1000 lines in all, the query server runs only a few at once: 32 divided by the
  number of shards. Others wait for up to a second and are then refused, with a request to try again. Ordinary searches do not wait for them.
  In Kubernetes a query server runs at most 64 searches at once instead of 256, because it has only 512 MiB.
- **Clients that do not read.** Once an answer is ready, its search no longer counts as running, so a client that takes its time does not keep others
  from searching. It has 30 seconds to read the whole answer, and must not stop for more than 5. Because unread answers take up memory, this holds
  for 32 MiB of them. Beyond that, the searches count as running until their answers are read, so hundreds of slow clients can still block others.
  A search with a large answer keeps its place among those until the answer is read.
- **Wrong files.** Every segment says which shard it is, and of how many. The query server never uses an answer from a server that has another shard
  than it was told, and treats that server as failed until it has the right one.
- **New indexes.** The ingester writes a complete new generation, then moves a symbolic link to it. Shards load it on SIGHUP, while searches that
  are under way finish on the old one. In Kubernetes each shard server copies its segment when it starts, so a new index needs a rolling restart.
- **The index before.** A shard server also keeps the previous generation, and searches it when a request names it. A segment of another shard or
  shard count is refused, and the shard server goes on with what it has. So another number of shards needs a second set of servers. The second segment
  needs its own disk space, which is only freed when the server lets go of it, and as much address space. It takes no memory that the system cannot
  take back, but a server that starts checks both files, so it starts later.
- **One generation per search.** If a line has moved to a file in another shard, the old index of one shard and the new one of another have it twice or
  not at all. The query server therefore asks every replica once a second which generations it has, and searches the same one on all shards, backups
  included: the one that most shards have, and among equals the one that most replicas name as their current one. So searches move to a new index once
  it is on every shard and on most replicas. Going back to an older index works the same way. If a replica turns out not to have the generation, the
  choice is made again, and shards whose answers do not fit are asked once more.
- **Limits of that.** During an update, a shard has no backup for a while if only one of its replicas has the generation in use. If no generation is on
  every shard, an answer combines two. It is then marked incomplete, and names the shards that differ from the others. This happens if an update
  begins before the last one is on all shards, or if the only replica with the generation that the other shards have is down.

## How it is tested

- Random regular expressions are run through the engine and through a plain RE2 scan of the same text. The lines have to be the same.
- The same comparison runs on the test suites of other regex engines and on two public collections of regular expressions from real software.
- Every possible truncation and every single damaged byte of a segment has to be detected.
- Fuzzers feed the engine damaged segments and arbitrary patterns, all but the one for the planner under address and undefined-behaviour sanitizers.
- A system test kills and restarts servers under load. It compares the totals of every complete answer with a full scan, and checks that the others name
  the missing shard.

## What it does not do

- It does not update an index in place. A change means a new generation.
- It keeps no history of indexes. `trawl-ingest --delete-old` deletes all generations but the current and the previous one, and in Kubernetes every new
  index does that. Going back further means indexing that commit again.
- It searches one commit per repository, not the history. Changes that are not committed are not searched; `trawl` only names the files.
- It has no users, no encryption and no limits per client. A server that strangers can reach needs a proxy in front of it that adds what is missing.
  Its metrics name the shard hosts, so they are on another address (`--status-listen`), which should not be reachable from outside.
- A match cannot span lines.
- It leaves out binary files, files over 8 MiB (unless told otherwise), files with a line over 256 KiB, symbolic links and submodules.
- It does not page through results. The totals are exact, but an answer lists at most 1,000 files with 1,000 lines each, and about 2 MiB from
  each shard, counting 128 bytes for each line and 16 for each match besides the text: some 11,000 lines of ordinary code.
- It cannot stop early once it has enough results, because it always reports exact totals. For very common strings, engines that stop early have an
  advantage.

## Choices and their price

| Choice | Instead of | Price |
|---|---|---|
| Trigrams without positions | Positions for every trigram, as in Zoekt | More candidates to check, but no positions to store |
| Chunks of 8 KiB | Whole files, or larger chunks | Longer posting lists, for far less text to read. On the Linux kernel, in four shards, the index adds 15.8% to the text, which is stored too |
| Whole new generations | Updates in place | A rebuild for every change, but no locks and no half-written index |
| RE2 | A backtracking engine | No backreferences or lookaround, but no pattern can take exponential time. Very large patterns are refused |
