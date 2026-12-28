package main

import (
	"os"
	"path/filepath"
	"testing"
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
	got, err := parseCounts("sending\n12 searches in 1s: ...\n{\"sent\": 12, \"failed\": 1, \"wrong_totals\": 2}\n")
	if err != nil || got.Sent != 12 || got.Failed != 1 || got.Wrong != 2 {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := parseCounts("sending\nerror: at the start\n"); err == nil {
		t.Error("accepted an output without counts")
	}
}
