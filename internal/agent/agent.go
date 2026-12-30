// Package agent lets coding agents search the project that they work on. It
// speaks the Model Context Protocol (MCP).
package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/local"
)

// Search runs a search in the project that dir is in, or that the agent was
// started in if dir is "". It also returns the project's top directory.
type Search func(ctx context.Context, dir string, q api.Query) (top string, answer *local.Answer, err error)

const instructions = "Searches the code of git projects on this machine through an index. " +
	"Prefer it to grep, ripgrep and similar tools for finding text or a pattern in a whole project."

const description = `Finds every line of a git project that matches a regular expression, through an index: milliseconds even in large projects.

The answer starts with exact totals, so you know whether you have seen all matches, and then shows the best files first. ` +
	`It covers the last commit. If there are uncommitted changes, the answer names the files; read or grep those yourself.

The pattern is matched against one line at a time, in RE2 syntax: no lookaround and no backreferences. ` +
	`Not searched: binary files, files over 8 MB or with a line over 256 KB, symbolic links, submodules, and files that git ignores.`

type input struct {
	Pattern    string `json:"pattern" jsonschema:"regular expression, such as func \\w+Search"`
	Literal    bool   `json:"literal,omitempty" jsonschema:"take the pattern as plain text"`
	IgnoreCase bool   `json:"ignore_case,omitempty" jsonschema:"ignore upper and lower case"`
	Files      string `json:"files,omitempty" jsonschema:"search only files whose path from the top directory of the project matches this regular expression, not a glob, such as \\.go$ or ^internal/"`
	Directory  string `json:"directory,omitempty" jsonschema:"absolute path of any directory in the project to search, which is always searched as a whole; by default the one you were started in"`
	MaxFiles   *int   `json:"max_files,omitempty" jsonschema:"how many files to show, 20 by default and at most 1000; 1 is enough if you only need the totals"`
	MaxLines   *int   `json:"max_lines,omitempty" jsonschema:"how many lines to show of each file, 5 by default and at most 1000"`
}

const (
	defaultFiles = 20
	defaultLines = 5
	timeout      = 30 * time.Second
)

// Answers are kept short, because an agent pays for every word it reads.
const (
	maxText    = 24 << 10 // of the matches in an answer
	maxLine    = 300      // bytes shown of a line
	maxChanged = 20       // changed files that are named
)

// NewServer returns a server with one tool, for one agent.
func NewServer(search Search, version string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "trawl", Title: "Trawl code search", Version: version},
		&mcp.ServerOptions{Instructions: instructions, Capabilities: &mcp.ServerCapabilities{}})
	closedWorld := false
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search",
		Description: description,
		Annotations: &mcp.ToolAnnotations{Title: "Search code", ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closedWorld},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
		q, err := in.query()
		if err != nil {
			return nil, nil, err
		}
		top, answer, err := search(ctx, in.Directory, q)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: describe(top, in.Files, answer)}}}, nil, nil
	})
	return server
}

func (in input) query() (api.Query, error) {
	q := api.Query{
		Pattern: in.Pattern, Literal: in.Literal, CaseInsensitive: in.IgnoreCase, File: in.Files,
		MaxFiles: defaultFiles, MaxLines: defaultLines, Timeout: timeout,
	}
	if in.MaxFiles != nil {
		q.MaxFiles = *in.MaxFiles
	}
	if in.MaxLines != nil {
		q.MaxLines = *in.MaxLines
	}
	switch {
	case q.Pattern == "":
		return q, errors.New("the pattern is empty")
	case q.MaxFiles < 1 || q.MaxLines < 1 || q.MaxFiles > api.MaxLimit || q.MaxLines > api.MaxLimit:
		return q, fmt.Errorf("max_files and max_lines must be between 1 and %d", api.MaxLimit)
	}
	return q, nil
}

// describe puts first what decides how much the rest can be relied on.
func describe(top, filter string, answer *local.Answer) string {
	matches, shownFiles, shown := list(answer.Files)
	var b strings.Builder
	stats := answer.Stats
	switch {
	case stats.LinesMatched == 0 && !answer.Incomplete && filter != "":
		fmt.Fprintf(&b, "No matches in the files of %s whose path matches %s. Paths are compared from there, such as src/main.go, so check that this fits any file.\n", top, filter)
	case stats.LinesMatched == 0 && !answer.Incomplete:
		fmt.Fprintf(&b, "No matches in the %d files of %s.\n", stats.FilesTotal, top)
	case stats.LinesMatched == 0:
		fmt.Fprintf(&b, "No matches found so far in %s.\n", top)
	case shown == stats.LinesMatched:
		fmt.Fprintf(&b, "%s in %s, all shown. Paths are relative to %s.\n", count(stats.LinesMatched, "matching line"), count(stats.FilesMatched, "file"), top)
	default:
		fmt.Fprintf(&b, "%s in %s; %d of these lines, from %s, are shown. To see others, use a narrower pattern, files, max_files or max_lines. Paths are relative to %s.\n",
			count(stats.LinesMatched, "matching line"), count(stats.FilesMatched, "file"), shown, count(shownFiles, "file"), top)
	}
	if answer.Incomplete {
		var reasons []string
		for _, p := range answer.Problems {
			reasons = append(reasons, fmt.Sprintf("part %d of the index %s", p.Shard, p.Message))
		}
		fmt.Fprintf(&b, "INCOMPLETE: matches may be missing, and the totals too low, because %s.\n", strings.Join(reasons, "; "))
	}
	if n := uint64(len(answer.Changed)); n == 1 {
		fmt.Fprintf(&b, "OLD VERSION SEARCHED: 1 file has uncommitted changes, which were not searched: %s\n", some(answer.Changed))
	} else if n > 1 {
		fmt.Fprintf(&b, "OLD VERSION SEARCHED: %d files have uncommitted changes, which were not searched: %s\n", n, some(answer.Changed))
	}
	if n := uint64(len(answer.New)); n == 1 {
		fmt.Fprintf(&b, "NOT SEARCHED: 1 new file that is not committed: %s\n", some(answer.New))
	} else if n > 1 {
		fmt.Fprintf(&b, "NOT SEARCHED: %d new files that are not committed: %s\n", n, some(answer.New))
	}
	if answer.NewFilesUnknown {
		b.WriteString("NOT SEARCHED: files that git does not track. There may be some; git status lists them.\n")
	}
	b.WriteString(matches)
	return b.String()
}

// some returns the first names, and how many more there are.
func some(names []string) string {
	text := strings.Join(names[:min(len(names), maxChanged)], ", ")
	if more := len(names) - maxChanged; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// list returns the matches by file, and how many files and lines that are.
func list(files []api.File) (text string, shownFiles, lines uint64) {
	var b strings.Builder
	for _, f := range files {
		var part strings.Builder
		fmt.Fprintf(&part, "\n%s", f.Path)
		if more := int(f.MatchingLines) > len(f.Lines); more {
			fmt.Fprintf(&part, " (%s)", count(uint64(f.MatchingLines), "matching line"))
		}
		part.WriteByte('\n')
		for _, l := range f.Lines {
			fmt.Fprintf(&part, "%d: %s\n", l.Number, shorten(l))
		}
		if b.Len()+part.Len() > maxText && b.Len() > 0 {
			break
		}
		b.WriteString(part.String())
		shownFiles++
		lines += uint64(len(f.Lines))
	}
	return b.String(), shownFiles, lines
}

// shorten returns the text of a line, or the part around the first match if it is
// long.
func shorten(l api.Line) string {
	text := strings.TrimSuffix(l.Text, "\r") // from a file with Windows line endings
	begin, end := 0, len(text)
	if len(text) > maxLine {
		if len(l.Ranges) > 0 {
			begin = min(max(l.Ranges[0].Begin-maxLine/3, 0), len(text)-maxLine)
		}
		end = begin + maxLine
		for begin > 0 && !utf8.RuneStart(text[begin]) {
			begin--
		}
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end++
		}
	}
	shortened := text[begin:end]
	if begin > 0 {
		shortened = "..." + shortened
	}
	if end < len(text) || l.Truncated {
		shortened += "..."
	}
	if l.Truncated && len(l.Ranges) == 0 {
		shortened += " [match is further right]"
	}
	return shortened
}

func count(n uint64, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}
