# When something goes wrong

## Messages

**`... is not in a git repository with a working tree`**: Trawl searches git projects. Go to one, or make one: `git init`, `git add -A`, `git commit`.

**`... has no commits yet`**: Only committed files are searched. Commit once.

**`N files changed since the last commit`**: not an error. These files were searched as they were in the last commit. Commit, or look at them
with another tool.

**`new files were not looked for`**: In a project this large, git needs too long to find files that it does not track. If there are any, they were not
searched. `git status` lists them.

**`incomplete, some matches may be missing`**: The search ran out of time, or a line was too long for so complex a pattern. Allow more time with `-timeout 1m`,
or use a simpler pattern.

**`printed X of Y matching lines`**: There are more matches than were shown. Use a narrower pattern or `-file`, or raise `-max-files` and `-max-lines`.

**`trawl-index is neither at ... nor in PATH`**: `trawl` needs the programs that came with it. Keep them in one directory, and make a link to `trawl`
instead of moving it.

**`the path ... is too long for a socket`**: The directory for indexes has a very long name. Choose a shorter one: `export TRAWL_CACHE=~/.trawl`.

**`the server of ... does not start`** or **`fails`**: The message has the reason, or the name of a log file. If it stays that way, `trawl -clear`
deletes all indexes, and the next search builds a new one.

**`invalid perl operator: (?=`** or **`(?!`**: RE2 has no lookaround. Search for more, and filter it: `trawl foo | grep -v foobar`.

## A match is missing

1. Is the line committed? `git grep PATTERN HEAD` searches the last commit, as Trawl does.
2. Is the file left out? Binary files, files over 8 MiB, files with a line over 256 KiB, symbolic links and submodules are.
3. Does the match span two lines? Trawl compares one line at a time.
4. Is upper and lower case different? Use `-i`.

If none of these is the reason, it is a bug, and a serious one. Please [report it](https://github.com/Aditya-Tripuraneni/trawl/issues) with the
pattern, the line, and what `trawl -version` prints.

## The agent does not see the tool

- Start the agent again. Most read their settings only then.
- `claude mcp list` or `codex mcp list` shows whether it is there and works.
- Use the full path of `trawl` in the settings, which `which trawl` prints.
- If it says that a directory is not in a git repository, start the agent in the project, or tell it the project's path.

## Something keeps running

After a search, a `trawl` process and up to four `trawl-shard` processes stay for each project, for 30 minutes after its last search. They need no processor
time while nobody searches. Most of the memory that they seem to use is the index file, which the system drops when it needs the room. `trawl -status` lists
the projects, and `trawl -stop` ends the processes.

## macOS says that a program cannot be opened

This happens if a browser downloaded the archive, because the programs are not signed by a registered Apple developer. Install Trawl with Homebrew
instead, or download the archive with `curl`.
