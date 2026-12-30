package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/local"
)

// fakeSearch answers every search the same way, and remembers the last one.
type fakeSearch struct {
	answer *local.Answer
	err    error

	dir   string
	query api.Query
}

func (f *fakeSearch) search(_ context.Context, dir string, q api.Query) (string, *local.Answer, error) {
	f.dir, f.query = dir, q
	return "/home/me/project", f.answer, f.err
}

// connect returns a client of a server that searches with f.
func connect(t *testing.T, f *fakeSearch) *mcp.ClientSession {
	t.Helper()
	here, there := mcp.NewInMemoryTransports()
	server, err := NewServer(f.search, "1.2.3").Connect(t.Context(), there, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Wait() })
	return client
}

func callSearch(t *testing.T, f *fakeSearch, arguments map[string]any) (text string, failed bool) {
	t.Helper()
	result, err := connect(t, f).CallTool(t.Context(), &mcp.CallToolParams{Name: "search", Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("got %d pieces of content, want 1", len(result.Content))
	}
	return result.Content[0].(*mcp.TextContent).Text, result.IsError
}

func file(path string, matching uint32, lines ...api.Line) api.File {
	return api.File{Repo: "project", Path: path, MatchingLines: matching, Lines: lines}
}

func line(number uint32, text string) api.Line { return api.Line{Number: number, Text: text} }

func answer(files, lines uint64, found ...api.File) *local.Answer {
	return &local.Answer{SearchResponse: &api.SearchResponse{
		Files: found,
		Stats: api.Stats{FilesMatched: files, LinesMatched: lines, FilesTotal: 120},
	}}
}

func TestOneToolThatIsReadOnly(t *testing.T) {
	list, err := connect(t, &fakeSearch{}).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 || list.Tools[0].Name != "search" {
		t.Fatalf("got %+v, want only the tool search", list.Tools)
	}
	tool := list.Tools[0]
	if a := tool.Annotations; a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("annotations %+v do not say that it only reads this machine", a)
	}
	// Every agent pays for this text in every conversation.
	if n := len(tool.Description); n > 900 {
		t.Errorf("the description has %d bytes", n)
	}
}

func TestAnswer(t *testing.T) {
	f := &fakeSearch{answer: answer(2, 3,
		file("a/b.go", 2, line(3, "func greet() {"), line(9, "\tgreet()\r")),
		file("main.go", 1, line(1, "greet")))}
	text, failed := callSearch(t, f, map[string]any{"pattern": "greet"})
	want := `3 matching lines in 2 files, all shown. Paths are relative to /home/me/project.

a/b.go
3: func greet() {
9: 	greet()

main.go
1: greet
`
	if failed || text != want {
		t.Errorf("failed %v, got\n%s\nwant\n%s", failed, text, want)
	}
}

func TestArguments(t *testing.T) {
	f := &fakeSearch{answer: answer(0, 0)}
	callSearch(t, f, map[string]any{"pattern": "a.b"})
	if f.dir != "" || f.query.Pattern != "a.b" || f.query.Literal || f.query.CaseInsensitive || f.query.File != "" ||
		f.query.MaxFiles != 20 || f.query.MaxLines != 5 {
		t.Errorf("only a pattern: got directory %q, query %+v", f.dir, f.query)
	}
	callSearch(t, f, map[string]any{"pattern": "a.b", "literal": true, "ignore_case": true, "files": `\.go$`,
		"directory": "/src/x", "max_files": 7, "max_lines": 8})
	if f.dir != "/src/x" || !f.query.Literal || !f.query.CaseInsensitive || f.query.File != `\.go$` ||
		f.query.MaxFiles != 7 || f.query.MaxLines != 8 {
		t.Errorf("everything: got directory %q, query %+v", f.dir, f.query)
	}
	for _, arguments := range []map[string]any{{}, {"pattern": ""}, {"pattern": "x", "max_files": 0}, {"pattern": "x", "max_files": 1001}, {"pattern": "x", "max_lines": -1}, {"pattern": "x", "path": "y"}} {
		if text, failed := callSearch(t, f, arguments); !failed {
			t.Errorf("%v: got %q, want an error", arguments, text)
		}
	}
}

func TestNoMatches(t *testing.T) {
	text, failed := callSearch(t, &fakeSearch{answer: answer(0, 0)}, map[string]any{"pattern": "x"})
	if want := "No matches in the 120 files of /home/me/project.\n"; failed || text != want {
		t.Errorf("failed %v, got %q, want %q", failed, text, want)
	}
}

// An agent must not take a filter that fits no file for proof that text is missing.
func TestNoMatchesWithAFilter(t *testing.T) {
	text, _ := callSearch(t, &fakeSearch{answer: answer(0, 0)}, map[string]any{"pattern": "x", "files": `^lib/.*\.go$`})
	want := "No matches in the files of /home/me/project whose path matches ^lib/.*\\.go$. " +
		"Paths are compared from there, such as src/main.go, so check that this fits any file.\n"
	if text != want {
		t.Errorf("got %q, want %q", text, want)
	}
}

func TestMatchBeyondTheCut(t *testing.T) {
	l := line(1, "ab")
	l.Truncated = true
	if text, _ := callSearch(t, &fakeSearch{answer: answer(1, 1, file("a.js", 1, l))}, map[string]any{"pattern": "x"}); !strings.Contains(text, "1: ab... [match is further right]\n") {
		t.Errorf("got\n%s", text)
	}
}

func TestSaysWhatIsLeftOut(t *testing.T) {
	text, _ := callSearch(t, &fakeSearch{answer: answer(30, 200, file("a.go", 12, line(1, "x"), line(2, "x")))}, map[string]any{"pattern": "x"})
	for _, want := range []string{"200 matching lines in 30 files; 2 of these lines, from 1 file, are shown.", "max_files", "\na.go (12 matching lines)\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

// An agent has to know when it cannot rely on the answer, also if there is none.
func TestSaysWhatIsMissing(t *testing.T) {
	a := answer(0, 0)
	a.Incomplete = true
	a.Problems = []api.Problem{{Shard: 1, Message: "did not answer in time"}}
	text, _ := callSearch(t, &fakeSearch{answer: a}, map[string]any{"pattern": "x"})
	if !strings.Contains(text, "INCOMPLETE") || !strings.Contains(text, "did not answer in time") || strings.Contains(text, "No matches in") {
		t.Errorf("got\n%s", text)
	}
}

func TestNamesChangedFiles(t *testing.T) {
	a := answer(0, 0)
	a.Changed = []string{"a.go", "b.go"}
	text, _ := callSearch(t, &fakeSearch{answer: a}, map[string]any{"pattern": "x"})
	if want := "OLD VERSION SEARCHED: 2 files have uncommitted changes, which were not searched: a.go, b.go\n"; !strings.Contains(text, want) {
		t.Errorf("no %q in\n%s", want, text)
	}
	a.Changed, a.New = nil, []string{"c.go"}
	text, _ = callSearch(t, &fakeSearch{answer: a}, map[string]any{"pattern": "x"})
	if want := "NOT SEARCHED: 1 new file that is not committed: c.go\n"; !strings.Contains(text, want) || strings.Contains(text, "OLD VERSION") {
		t.Errorf("no %q in\n%s", want, text)
	}
	a.New = nil
	for i := range 100 {
		a.Changed = append(a.Changed, fmt.Sprintf("file%d.go", i))
	}
	a.NewFilesUnknown = true
	text, _ = callSearch(t, &fakeSearch{answer: a}, map[string]any{"pattern": "x"})
	if !strings.Contains(text, "100 files have") || !strings.Contains(text, "file19.go and 80 more") || strings.Contains(text, "file20.go") {
		t.Errorf("got\n%s", text)
	}
	if !strings.Contains(text, "files that git does not track") {
		t.Errorf("nothing about new files in\n%s", text)
	}
}

func TestLongLinesAreCutAroundTheMatch(t *testing.T) {
	long := strings.Repeat("é", 1000) + "needle" + strings.Repeat("z", 1000)
	l := line(1, long)
	l.Ranges = []api.Range{{Begin: 2000, End: 2006}}
	text, _ := callSearch(t, &fakeSearch{answer: answer(1, 1, file("a.js", 1, l))}, map[string]any{"pattern": "needle"})
	if len(text) > 600 || !strings.Contains(text, "needle") || strings.Contains(text, "\uFFFD") {
		t.Errorf("got %d bytes:\n%s", len(text), text)
	}
}

func TestTotalSizeIsLimited(t *testing.T) {
	a := answer(1000, 1000)
	for i := range 1000 {
		a.Files = append(a.Files, file(fmt.Sprintf("f%d.go", i), 1, line(1, strings.Repeat("x", 200))))
	}
	text, _ := callSearch(t, &fakeSearch{answer: a}, map[string]any{"pattern": "x", "max_files": 1000})
	shown := strings.Count(text, "\n1: ")
	if len(text) > maxText+1000 || !strings.Contains(text, fmt.Sprintf("%d of these lines, from %d files, are shown", shown, shown)) {
		t.Errorf("got %d bytes with %d lines, starting with\n%.300s", len(text), shown, text)
	}
}

func TestErrorsReachTheAgent(t *testing.T) {
	text, failed := callSearch(t, &fakeSearch{err: errors.New("missing )")}, map[string]any{"pattern": "("})
	if !failed || !strings.Contains(text, "missing )") {
		t.Errorf("failed %v, got %q", failed, text)
	}
}
