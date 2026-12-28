package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

const testShards = 3

// answer makes the answer that a cluster gives if every shard is served from
// the generation named, "" for one that is missing. The first of them is the
// one that the search was meant for.
func answer(t *testing.T, truth *truth, query int, from [testShards]string) *api.SearchResponse {
	t.Helper()
	resp := &api.SearchResponse{}
	lists := map[string]bool{}
	var meant string
	for shard, name := range from {
		if name == "" {
			resp.Incomplete = true
			resp.Problems = append(resp.Problems, api.Problem{Shard: shard, Message: "could not be reached"})
			continue
		}
		if meant == "" {
			meant = name
		}
		if name != meant {
			resp.Incomplete = true
			resp.Problems = append(resp.Problems, api.Problem{Shard: shard, Message: "differs from the rest"})
		}
		if !slices.Contains(resp.Generations, name) {
			resp.Generations = append(resp.Generations, name)
		}
		g := truth.generations[name]
		all := g.shards[query][shard]
		resp.Stats.FilesMatched += all.files
		resp.Stats.LinesMatched += all.lines
		resp.Stats.FilesTotal += all.indexed
		for path, found := range g.files[query] {
			if len(resp.Files) < maxFiles && !lists[path] && testShardOf[name][path] == shard {
				lists[path] = true
				resp.Files = append(resp.Files, api.File{Repo: repoName, Path: path, MatchingLines: found.lines,
					Lines: []api.Line{{Number: found.first}}})
			}
		}
	}
	return resp
}

var testShardOf = map[string]map[string]int{}

func newTestTruth(t *testing.T) *truth {
	t.Helper()
	generations := makeGenerations(200, testShards)
	for _, g := range generations {
		testShardOf[g.name] = map[string]int{}
		for _, doc := range g.docs {
			testShardOf[g.name][doc.path] = doc.shard
		}
	}
	truth, err := newTruth(testShards, generations)
	if err != nil {
		t.Fatal(err)
	}
	return truth
}

const (
	oldIndex = "generation-a"
	newIndex = "generation-b"
	inEvery  = 1 // a query with matches in every file
)

// The judge is only worth something if the two generations can be told apart
// in every shard.
func TestGenerationsDiffer(t *testing.T) {
	truth := newTestTruth(t)
	for shard := range testShards {
		if before, after := truth.generations[oldIndex].shards[inEvery][shard], truth.generations[newIndex].shards[inEvery][shard]; before == after {
			t.Errorf("shard %d has %+v in both", shard, before)
		}
	}
}

func TestJudgeAccepts(t *testing.T) {
	truth := newTestTruth(t)
	for _, test := range []struct {
		from [testShards]string
		want outcome
	}{
		{[testShards]string{oldIndex, oldIndex, oldIndex}, right},
		{[testShards]string{newIndex, oldIndex, newIndex}, mixed},
		{[testShards]string{newIndex, oldIndex, oldIndex}, mixed},
		{[testShards]string{"", newIndex, newIndex}, incomplete},
		{[testShards]string{oldIndex, "", newIndex}, mixedWithGaps},
	} {
		for query, q := range queries {
			if got, err := truth.judge(query, answer(t, truth, query, test.from)); err != nil || got != test.want {
				t.Errorf("%s from %q: %q, %v; want %q", q.Name, test.from, got, err, test.want)
			}
		}
	}
	for want, from := range map[outcome][testShards]string{
		incomplete:    {oldIndex, oldIndex, oldIndex},
		mixedWithGaps: {oldIndex, newIndex, oldIndex}, // the late shard has two problems then
	} {
		late := answer(t, truth, inEvery, from)
		late.Incomplete = true
		late.Problems = append(late.Problems, api.Problem{Shard: 1, Message: "could not search everything in time"})
		late.Stats.LinesMatched--
		if got, err := truth.judge(inEvery, late); err != nil || got != want {
			t.Errorf("%q, %v; want %q", got, err, want)
		}
	}
}

func TestJudgeRejects(t *testing.T) {
	truth := newTestTruth(t)
	whole := [testShards]string{oldIndex, oldIndex, oldIndex}
	for _, test := range []struct {
		name  string
		from  [testShards]string
		spoil func(*api.SearchResponse)
		want  string
	}{
		{"a line too few", whole, func(r *api.SearchResponse) { r.Stats.LinesMatched-- }, "no combination"},
		{"a file too many", whole, func(r *api.SearchResponse) { r.Stats.FilesMatched++ }, "no combination"},
		{"a shard that was left out quietly", [testShards]string{oldIndex, "", oldIndex},
			func(r *api.SearchResponse) { r.Incomplete, r.Problems = false, nil }, "no combination"},
		{"the wrong shard blamed", [testShards]string{oldIndex, "", oldIndex},
			func(r *api.SearchResponse) { r.Problems[0].Shard = 0 }, "no combination"},
		{"incomplete for no reason", whole, func(r *api.SearchResponse) { r.Incomplete = true }, "with 0 problems"},
		{"a generation hidden", [testShards]string{oldIndex, newIndex, oldIndex},
			func(r *api.SearchResponse) { r.Generations = r.Generations[:1] }, "no combination"},
		{"two generations without a word", [testShards]string{oldIndex, newIndex, oldIndex},
			func(r *api.SearchResponse) { r.Incomplete, r.Problems = false, nil }, "without saying so"},
		{"two generations, with the wrong shard blamed", [testShards]string{oldIndex, newIndex, oldIndex},
			func(r *api.SearchResponse) { r.Problems[0].Shard = 0 }, "no combination"},
		{"one shard blamed three times", [testShards]string{oldIndex, newIndex, oldIndex},
			func(r *api.SearchResponse) { r.Problems = append(r.Problems, r.Problems[0], r.Problems[0]) }, "odd list"},
		{"two generations, but only a missing shard is mentioned", [testShards]string{oldIndex, newIndex, ""},
			func(r *api.SearchResponse) { r.Problems = r.Problems[1:] }, "no combination"},
		{"two generations, and a wrong count in a file", [testShards]string{oldIndex, newIndex, oldIndex},
			func(r *api.SearchResponse) { r.Files[0].MatchingLines-- }, "wrong about"},
		{"a generation that did not answer", [testShards]string{oldIndex, "", oldIndex},
			func(r *api.SearchResponse) { r.Generations = append(r.Generations, newIndex) }, "no combination"},
		{"an unknown generation", whole, func(r *api.SearchResponse) { r.Generations[0] = "other" }, "unknown generation"},
		{"a file missing from the list", whole, func(r *api.SearchResponse) { r.Files = r.Files[1:] }, "lists 4 files"},
		{"a wrong line number", whole, func(r *api.SearchResponse) { r.Files[0].Lines[0].Number++ }, "wrong about"},
		{"a wrong count in a file", whole, func(r *api.SearchResponse) { r.Files[0].MatchingLines++ }, "wrong about"},
		{"a file of the other generation", whole, func(r *api.SearchResponse) { r.Files[0].Path = "drivers/new/file200.c" }, "wrong about"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resp := answer(t, truth, inEvery, test.from)
			test.spoil(resp)
			if _, err := truth.judge(inEvery, resp); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want an error with %q", err, test.want)
			}
		})
	}
}

// The same index must always list the same files.
func TestJudgeRemembersTheBest(t *testing.T) {
	truth := newTestTruth(t)
	resp := answer(t, truth, inEvery, [testShards]string{oldIndex, oldIndex, oldIndex})
	if _, err := truth.judge(inEvery, resp); err != nil {
		t.Fatal(err)
	}
	resp.Files[0], resp.Files[1] = resp.Files[1], resp.Files[0]
	if _, err := truth.judge(inEvery, resp); err == nil {
		t.Error("another order was accepted")
	}
}
