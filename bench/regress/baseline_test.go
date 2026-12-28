package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

func sample() *baseline {
	return &baseline{
		Corpus:  []harness.Repo{{Name: "r", Commit: "c"}},
		Index:   counts{"index_bytes": 1000, "files": 7},
		Queries: map[string]counts{"a": {"files_scanned": 100, "lines_matched": 5}, "b": {"files_scanned": 0}},
	}
}

func TestCompare(t *testing.T) {
	for name, c := range map[string]struct {
		change        func(*baseline)
		worse, better int
	}{
		"the same":          {func(*baseline) {}, 0, 0},
		"2% more":           {func(b *baseline) { b.Queries["a"]["files_scanned"] = 102 }, 0, 0},
		"more than 2% more": {func(b *baseline) { b.Queries["a"]["files_scanned"] = 103 }, 1, 0},
		"more than nothing": {func(b *baseline) { b.Queries["b"]["files_scanned"] = 1 }, 1, 0},
		"better":            {func(b *baseline) { b.Queries["a"]["files_scanned"] = 50 }, 0, 1},
		"larger index":      {func(b *baseline) { b.Index["index_bytes"] = 1021 }, 1, 0},
		"fewer lines found": {func(b *baseline) { b.Queries["a"]["lines_matched"] = 4 }, 1, 0},
		"new count":         {func(b *baseline) { b.Queries["a"]["regex_calls"] = 0 }, 1, 0},
		"count gone":        {func(b *baseline) { delete(b.Queries["a"], "files_scanned") }, 1, 0},
		"new query":         {func(b *baseline) { b.Queries["c"] = counts{} }, 1, 0},
		"query gone":        {func(b *baseline) { delete(b.Queries, "b") }, 1, 0},
		"other corpus":      {func(b *baseline) { b.Corpus[0].Commit = "d" }, 1, 0},
		"worse here, better there": {func(b *baseline) {
			b.Index["index_bytes"] = 500
			b.Queries["a"]["files_scanned"] = 200
		}, 1, 1},
	} {
		got := sample()
		c.change(got)
		worse, better := compare(sample(), got)
		if len(worse) != c.worse || len(better) != c.better {
			t.Errorf("%s: worse %q, better %q", name, worse, better)
		}
	}
}

func TestEncode(t *testing.T) {
	content, err := sample().encode()
	if err != nil {
		t.Fatal(err)
	}
	var back baseline
	if err := json.Unmarshal(content, &back); err != nil {
		t.Fatalf("%v in\n%s", err, content)
	}
	if !reflect.DeepEqual(&back, sample()) {
		t.Errorf("got %+v from\n%s", back, content)
	}
}
