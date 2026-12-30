# Coding agents

Trawl gives a coding agent a tool called `search`. It finds every match in a project with one call, and the answer starts with what the agent has to
know about it:

```
3 matching lines in 1 file, all shown. Paths are relative to /home/me/my-project.
OLD VERSION SEARCHED: 1 file has uncommitted changes, which were not searched: cmd/main.go

internal/ingest/corpus.go
108: // hasLongLine reports whether a line is longer than maxLineBytes, not counting
110: func hasLongLine(content []byte) bool {
145: 			if hasLongLine(content) {
```

So the agent knows whether it has seen everything, and which files it has to look at itself. Answers are short: 20 files and 5 lines of each,
unless it asks for more.

Everything happens on your machine. The agent starts `trawl` itself and talks to it through the
[Model Context Protocol](https://modelcontextprotocol.io) (MCP). There is no account, and Trawl sends nothing anywhere. What the agent does with the
answers is up to the agent.

## Connect

```sh
trawl -setup
```

This looks for Claude Code, Codex and Cursor, shows what it would do, and asks. If one of them is connected to a Trawl that you installed in another
way before, it replaces that. Start the agent again afterwards. Then try it: ask the agent to "use trawl
to find" something.

By hand, it is one command for each agent:

| Agent | Connect | Disconnect |
|---|---|---|
| Claude Code | `claude mcp add --scope user trawl -- trawl -mcp` | `claude mcp remove --scope user trawl` |
| Codex | `codex mcp add trawl -- trawl -mcp` | `codex mcp remove trawl` |
| VS Code | `code --add-mcp '{"name":"trawl","command":"trawl","args":["-mcp"]}'` | delete it in the list of MCP servers |

Cursor and most others have a file for it, which is `~/.cursor/mcp.json` for Cursor:

```json
{
  "mcpServers": {
    "trawl": {
      "command": "/opt/homebrew/bin/trawl",
      "args": ["-mcp"]
    }
  }
}
```

Use the full path, which `which trawl` prints. Programs with a window often do not know the `PATH` of your terminal.

## Get the agent to use it

Agents have their own ways to search, and some stay with them out of habit. A line in the file with your instructions for them helps, such as
`AGENTS.md` or `CLAUDE.md`:

```
To find text or a pattern in the whole project, use the search tool of trawl instead of grep. It finds every match.
```

Agents usually ask you before they use a new tool. In Claude Code, answer that it may always use it, or allow `mcp__trawl__search` in the settings.

## The tool

| Argument | Meaning |
|---|---|
| `pattern` | The regular expression, in [RE2 syntax](https://github.com/google/re2/wiki/Syntax) |
| `literal` | Take the pattern as plain text |
| `ignore_case` | Ignore upper and lower case |
| `files` | Only files whose path from the top of the project matches this regular expression |
| `directory` | The absolute path of any directory in the project to search. It only chooses the project, which is always searched as a whole. By default it is the directory in which the agent was started |
| `max_files`, `max_lines` | How many files to show (20), and how many lines of each (5). No more than 1000 |

`$TRAWL_SERVER` makes no difference to it: agents search projects on this machine. It searches what `trawl` itself would: see [What is searched](getting-started.md#what-is-searched).
