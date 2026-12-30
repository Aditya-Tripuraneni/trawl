# Getting started

## Install

Trawl runs on macOS 15 or later and on Linux, on Arm and x86 processors. It needs git.

**With Homebrew**, on both systems:

```sh
brew install aditya-tripuraneni/tap/trawl
```

**From an archive.** The [latest release](https://github.com/Aditya-Tripuraneni/trawl/releases/latest) has one for each system: `linux-arm64`,
`linux-x86_64`, `macos-arm64` and `macos-x86_64`. The programs need nothing else to be installed; on Linux they need glibc 2.35 or later, as in Ubuntu
22.04, Debian 12 and Fedora 36. For example:

```sh
mkdir -p ~/.local/share ~/.local/bin
curl -fL https://github.com/Aditya-Tripuraneni/trawl/releases/latest/download/trawl-linux-x86_64.tar.gz | tar -xz -C ~/.local/share
ln -sf ~/.local/share/trawl/trawl* ~/.local/bin/
```

This works if `~/.local/bin` is in your `PATH`. Keep the programs of the archive together, because `trawl` starts the others. On a Mac, download with
`curl` as above: programs that a browser downloaded are blocked, because they are not signed by a registered Apple developer.

**From source.** See [Working on Trawl](development.md).

Check that it works:

```sh
trawl -version
```

## Your first search

Go to any git project, or to a directory inside of one:

```sh
cd my-project
trawl 'TODO|FIXME'
```

The output looks like grep's: the file, the line number and the line. Paths start from where you are. The best matches come first.

The first search in a project builds an index, which takes a second or two for most and a few seconds for something like the Linux kernel. It
also leaves a small server in the background, which answers the next searches. The server follows new commits and branches, and
stops after 30 minutes without a search.

## What is searched

Trawl searches the **last commit** of the branch that you are on, in the whole project, also if you are in a subdirectory.

- Files with changes that are not committed are searched as they were in the last commit. New files are not searched. Trawl names both after the
  matches.
- In a very large project, looking for new files takes git too long. Trawl then says that it did not look for them.
- Binary files, files over 8 MiB, files with a line over 256 KiB, symbolic links, submodules and files that git ignores are left out, without a word.
- Of a line over 512 bytes, the terminal shows only the beginning. The match counts wherever it is.

## Patterns

Patterns are regular expressions in [RE2 syntax](https://github.com/google/re2/wiki/Syntax). That is what most tools understand, but without lookaround
and backreferences. A pattern is compared with one line at a time, so `^` and `$` are the ends of a line, and no match spans two.

Put patterns in single quotes, so that the shell leaves them alone. Upper and lower case differ unless you say `-i`. If you
look for text with characters such as `(`, `.` or `*` in it, use `-F`.

## Options

| Option | Meaning |
|---|---|
| `-i` | Ignore case |
| `-F` | Take the pattern as plain text |
| `-file REGEX` | Only files whose path from the top of the project matches this regular expression, such as `-file '\.go$'` or `-file '^docs/'` |
| `-max-files N` | Show matches from at most N files (50, and no more than 1000) |
| `-max-lines N` | Show at most N lines of each file (10, and no more than 1000) |
| `-json` | Print the answer as JSON |
| `-timeout DURATION` | Give up after this long (10s); building the index does not count |
| `-server URL` | Ask a [trawl server](cluster.md) instead of searching the project that you are in; `$TRAWL_SERVER` sets it for good |
| `-repo REGEX` | With `-server`: only repositories whose name matches |
| `-setup` | [Connect coding agents](agents.md) |
| `-status` | List the projects that have an index, its size, and whether a server runs |
| `-stop` | Stop all servers in the background; the next search starts one again |
| `-clear` | Stop them and delete all indexes |
| `-version` | Print the version |

Options may come before or after the pattern. Use `--` before a pattern that starts with `-`. If there are more matches than the limits allow, the last line
says how many there are in all.

**Exit status**, as with grep: 0 if lines match, 1 if none do, 2 after an error or if the search could not finish. Changes that are not committed make no
difference to it.

**JSON.** `files` has the matches: `path`, `matching_lines` and `lines`, each with `number`, `text` and the `ranges` of the matches in it, in bytes.
`stats` has the totals `files_matched` and `lines_matched`. `incomplete` says that the search could not finish, and `problems` why. `changed` and `new`
name files that are not committed as they are now.

## Where the index is

On macOS in `~/Library/Caches/trawl`, on Linux in `~/.cache/trawl`; `$TRAWL_CACHE` sets another directory. Only you can read it. An index contains
the text of the files, and takes up a little more space than they do; after a commit, the one before it is kept as well. Trawl deletes indexes that have
not been used for 30 days.

## Uninstall

1. If you connected coding agents, [disconnect them](agents.md#connect).
2. `trawl -clear` stops the servers and deletes all indexes.
3. `brew uninstall trawl`, or for an archive `rm -r ~/.local/share/trawl ~/.local/bin/trawl*`.
