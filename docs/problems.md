# When something goes wrong

## Messages

**`... is not in a git repository with a working tree`**: Trawl searches git projects. Go to one, or make one: `git init`, `git add -A`, `git commit`.

**`... has no commits yet`**: Only committed files are searched. Commit once.

**`N files changed since the last commit`** and **`N new files were not searched`**: not an error. Trawl searches the last commit. Commit, or look at
these files with another tool.

**`files that git does not track were not looked for`**: In a project this large, git needs too long to find them. If there are any, they were not
searched. `git status` lists them.

**`incomplete, some matches may be missing`**: The search ran out of time, or a line was too long for so complex a pattern. Allow more time with
`-timeout 1m`, or use a simpler pattern. **`The search took too long`** means the same, with nothing found in time.

**`printed X of Y matching lines`**: There are more matches than were shown. Use a narrower pattern or `-file`, or raise `-max-files` and `-max-lines`,
up to 1000 each. The number of matching lines is right in any case.

**`trawl-index is neither at ... nor in PATH`**: `trawl` needs the programs that came with it. Keep them in one directory, and make a link to `trawl`
instead of moving it.

**`the path ... is too long for a socket`**: The directory for indexes has a very long name. Choose a shorter one: `export TRAWL_CACHE=~/.trawl`.

**`the server of ... does not start`** or **`fails`**: The message has the reason, or the name of a log file. If it stays that way, `trawl -clear`
deletes all indexes, and the next search builds a new one.

**`missing )`**, **`no argument for repetition operator`** and the like: The pattern is not a valid regular expression. To look for plain text, use
`-F`. Remember that `-file` takes a regular expression as well: `'\.go$'` rather than `*.go`.

**`invalid perl operator: (?=`**, **`(?!`** or **`(?<`**, **`invalid escape sequence: \1`**: RE2 has no lookaround and no backreferences. Search for
more, and filter the lines: `trawl -max-files 1000 -max-lines 1000 foo | grep -v foobar`.

**`the pattern needs a line break`**: A match cannot span lines. Search for a part that is on one line.

**`object ... is missing or damaged`**: The repository lacks the text of a committed file. If it is a partial clone, made with `git clone --filter`,
`git fetch --refetch --no-filter` gets everything. If not, `git fsck` shows what is damaged.

**`others may be able to change what is in ...`**: Trawl keeps its indexes only where nobody else can write. Set `TRAWL_CACHE` to another directory, or
take the permission away: `chmod go-w DIRECTORY`.

## A match is missing

1. Is the line committed? In the top directory of the project, `git grep -P PATTERN HEAD` searches the last commit, as Trawl does.
2. Is the file left out? Binary files, files over 8 MiB, files with a line over 256 KiB, symbolic links, submodules and files that git ignores are.
3. Does the match span two lines? Trawl compares one line at a time.
4. Is upper and lower case different? Use `-i`.

If none of these is the reason, it is a bug, and a serious one. Please [report it](https://github.com/Aditya-Tripuraneni/trawl/issues) with the
pattern, the line, and what `trawl -version` prints.

## The agent does not see the tool

- Start the agent again. Most read their settings only then.
- `claude mcp list` or `codex mcp list` shows whether it is connected. In the agent itself, `/mcp` shows whether it works.
- Use the full path of `trawl` in the settings, which `which trawl` prints.
- If it says that a directory is not in a git repository, start the agent in the project, or tell it the project's path.

## Something keeps running

After a search, a `trawl` process and up to four `trawl-shard` processes stay for each project, for 30 minutes after its last search. They need no processor
time while nobody searches. Most of the memory that they seem to use is the index file, which the system drops when it needs the room. `trawl -status` lists
the projects, and `trawl -stop` ends the processes.

## macOS says that a program cannot be opened

This happens if a browser downloaded the archive, because the programs are not signed by a registered Apple developer. Install Trawl with Homebrew
instead, or download the archive with `curl`.
