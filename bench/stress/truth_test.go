package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

const testShards = 3

// answer makes the answer that a cluster gives if every shard is served from
// the generation named, "" for one that is missing.
func answer(t *testing.T, truth *truth, query int, from [testShards]string) *api.SearchResponse {
	t.Helper()
	resp := &api.SearchResponse{}
	lists := map[string]bool{}
	for shard, name := range from {
		if name == "" {
			resp.Incomplete = true
			resp.Problems = append(resp.Problems, api.Problem{Shard: shard, Message: "could not be reached"})
			continue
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
	for _, from := range [][testShards]string{
		{oldIndex, oldIndex, oldIndex},
		{newIndex, oldIndex, newIndex},
		{"", newIndex, newIndex},
		{oldIndex, "", newIndex},
	} {
		for query, q := range queries {
			if err := truth.judge(query, answer(t, truth, query, from)); err != nil {
				t.Errorf("%s from %q: %v", q.Name, from, err)
			}
		}
	}
	partial := answer(t, truth, inEvery, [testShards]string{oldIndex, oldIndex, oldIndex})
	partial.Incomplete = true
	partial.Problems = []api.Problem{{Shard: 1, Message: "ran out of time before it had searched everything"}}
	partial.Stats.LinesMatched--
	if err := truth.judge(inEvery, partial); err != nil {
		t.Error(err)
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
		{"a generation that did not answer", whole,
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
			if err := truth.judge(inEvery, resp); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want an error with %q", err, test.want)
			}
		})
	}
}

// The same index must always list the same files.
func TestJudgeRemembersTheBest(t *testing.T) {
	truth := newTestTruth(t)
	resp := answer(t, truth, inEvery, [testShards]string{oldIndex, oldIndex, oldIndex})
	if err := truth.judge(inEvery, resp); err != nil {
		t.Fatal(err)
	}
	resp.Files[0], resp.Files[1] = resp.Files[1], resp.Files[0]
	if err := truth.judge(inEvery, resp); err == nil {
		t.Error("another order was accepted")
	}
}
