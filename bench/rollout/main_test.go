package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func TestAllowed(t *testing.T) {
	tr := truth{Queries: queries()[:1], Generations: map[string][][]totals{
		"old": {{{1, 10}, {2, 20}}},
		"new": {{{3, 300}, {4, 4000}}},
	}}
	for _, c := range []struct {
		generations []string
		got         totals
		want        bool
	}{
		{[]string{"old"}, totals{3, 30}, true},
		{[]string{"new"}, totals{7, 4300}, true},
		{[]string{"new"}, totals{3, 30}, false},
		{[]string{"old"}, totals{1, 10}, false}, // a shard is missing
		{[]string{"new", "old"}, totals{5, 4010}, true},
		{[]string{"new", "old"}, totals{5, 320}, true},
		{[]string{"new", "old"}, totals{3, 30}, false}, // all from one of the two
	} {
		if got, err := tr.allowed(0, c.generations, c.got); err != nil || got != c.want {
			t.Errorf("%v %+v: %v, %v", c.generations, c.got, got, err)
		}
	}
	for _, generations := range [][]string{nil, {"other"}, {"old", "other"}} {
		if _, err := tr.allowed(0, generations, totals{3, 30}); err == nil {
			t.Errorf("%v: accepted", generations)
		}
	}
}

func TestJudge(t *testing.T) {
	tr := truth{Queries: queries()[:1], Generations: map[string][][]totals{
		"old": {{{1, 10}, {2, 20}}},
		"new": {{{3, 300}, {4, 4000}}},
	}}
	other := api.Problem{Shard: 1, Message: "differs from the rest"}
	missing := api.Problem{Shard: 1, Message: "could not be reached"}
	for _, c := range []struct {
		name        string
		generations []string
		problems    []api.Problem
		got         totals
		want        outcome
	}{
		{"one generation", []string{"new"}, nil, totals{7, 4300}, right},
		{"totals of the other", []string{"new"}, nil, totals{3, 30}, wrong},
		{"totals of neither", []string{"new"}, nil, totals{3, 31}, wrong},
		{"two without a word", []string{"new", "old"}, nil, totals{5, 4010}, wrong},
		{"two that says so", []string{"new", "old"}, []api.Problem{other}, totals{5, 4010}, mixed},
		{"two that says so, but fits neither", []string{"new", "old"}, []api.Problem{other}, totals{5, 4011}, wrong},
		{"a shard is missing", []string{"old"}, []api.Problem{missing}, totals{1, 10}, incomplete},
		{"a shard is missing without a word", []string{"old"}, nil, totals{1, 10}, wrong},
	} {
		resp := &api.SearchResponse{Generations: c.generations, Incomplete: len(c.problems) > 0, Problems: c.problems,
			Stats: api.Stats{FilesMatched: c.got.Files, LinesMatched: c.got.Lines}}
		if got, why := tr.judge(0, resp); got != c.want || (got == right) != (why == "") {
			t.Errorf("%s: %q, %q", c.name, got, why)
		}
	}
}

func TestScanTree(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"r/a": "Searcher\nx\nSearcher Searcher", "r/sub/b": "Searcher\n", "r/c": "none"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tr := truth{Queries: queries()[:1], Generations: map[string][][]totals{}}
	if err := tr.scanTree("g", dir, 2); err != nil {
		t.Fatal(err)
	}
	found := tr.Generations["g"][0]
	if got := found[0].plus(found[1]); got != (totals{2, 3}) {
		t.Errorf("found %+v", found)
	}
	if err := tr.scanTree("g", t.TempDir(), 2); err == nil {
		t.Error("accepted a directory without files")
	}
}

func TestParseCounts(t *testing.T) {
	got, err := parseCounts("sending\n12 searches in 1s: ...\n{\"sent\": 12, \"failed\": 1, \"wrong\": 2}\n")
	if err != nil || got.Sent != 12 || got.Failed != 1 || got.Wrong != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := parseCounts("sending\nerror: at the start\n"); err == nil {
		t.Error("accepted an output without counts")
	}
}
