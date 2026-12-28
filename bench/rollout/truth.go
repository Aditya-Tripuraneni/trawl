package main

import (
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// totals are the counts in an answer.
type totals struct {
	Files uint64 `json:"files"`
	Lines uint64 `json:"lines"`
}

func (t totals) plus(other totals) totals {
	return totals{t.Files + other.Files, t.Lines + other.Lines}
}

// truth is what a plain scan of the files finds.
type truth struct {
	Queries []harness.Query `json:"queries"`
	// Generations holds, for each generation of the index, what every query
	// finds in every shard: [query][shard].
	Generations map[string][][]totals `json:"generations"`
}

func queries() []harness.Query {
	return []harness.Query{
		{Name: "literal", Pattern: "Searcher", Literal: true},
		{Name: "in most files", Pattern: "the", Literal: true},
		{Name: "rare", Pattern: "SearcherBuilder::new()", Literal: true},
		{Name: "nowhere", Pattern: "not_in_any_file", Literal: true},
		{Name: "regex", Pattern: `pub fn [a-z_]+\(&self\)`},
		{Name: "alternation", Pattern: "unwrap|expect|panic"},
		{Name: "any case", Pattern: "ripgrep", CaseInsensitive: true},
		{Name: "anchored", Pattern: `^\}$`},
		{Name: "no trigram", Pattern: `[0-9][0-9]`},
		{Name: "version", Pattern: `1[56]\.[0-9]\.0`},
	}
}

// scanTree adds a generation whose files are in dir, as trawl-ingest --export
// left them: dir/REPO/PATH.
func (t *truth) scanTree(generation, dir string, shards int) error {
	found := make([][]totals, len(t.Queries))
	for i := range found {
		found[i] = make([]totals, shards)
	}
	files := 0
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		files++
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		shard := shardOf(name, shards)
		for i, q := range t.Queries {
			re, err := q.Regexp()
			if err != nil {
				return err
			}
			if lines := harness.MatchingLines(re, string(content)); lines > 0 {
				found[i][shard] = found[i][shard].plus(totals{1, lines})
			}
		}
		return nil
	})
	if err == nil && files == 0 {
		err = fmt.Errorf("%s has no files", dir)
	}
	t.Generations[generation] = found
	return err
}

// shardOf returns the shard of the file REPO/PATH. It repeats the rule of
// trawl-ingest, which is needed to judge answers given while one shard is
// updated and another is not.
func shardOf(name string, shards int) int {
	h := fnv.New64a()
	for i := range len(name) {
		if name[i] == filepath.Separator {
			h.Write([]byte(name[:i] + "\x00" + filepath.ToSlash(name[i+1:])))
			break
		}
	}
	return int(h.Sum64() % uint64(shards))
}

// outcome is what became of a search that got an answer.
type outcome string

const (
	right      outcome = "right"
	mixed      outcome = "mixed"      // from several generations, but says so, and lacks nothing
	incomplete outcome = "incomplete" // lacks a shard, and says so
	wrong      outcome = "wrong"
)

// judge returns what is to be thought of an answer, and why if it is not right.
func (t *truth) judge(query int, resp *api.SearchResponse) (o outcome, why string) {
	several := len(resp.Generations) > 1
	switch {
	case resp.Incomplete && !several:
		return incomplete, fmt.Sprintf("%+v", resp.Problems)
	case several && !resp.Incomplete:
		return wrong, fmt.Sprintf("combines %q without saying so", resp.Generations)
	}
	got := totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched}
	if ok, err := t.allowed(query, resp.Generations, got); err != nil {
		return wrong, err.Error()
	} else if !ok {
		return wrong, fmt.Sprintf("%+v is not what %q has; problems: %+v", got, resp.Generations, resp.Problems)
	}
	if several {
		return mixed, fmt.Sprintf("%+v", resp.Problems)
	}
	return right, ""
}

// allowed reports whether a query may have these totals in an answer that names
// these generations. Every shard answers from one of them, and each of them is
// named because at least one shard did.
func (t *truth) allowed(query int, generations []string, got totals) (bool, error) {
	shards := 0
	for _, g := range generations {
		found, ok := t.Generations[g]
		if !ok {
			return false, fmt.Errorf("names generation %q, which never existed", g)
		}
		shards = len(found[query])
	}
	if shards == 0 {
		return false, fmt.Errorf("names no generation")
	}
	var try func(shard int, used map[string]int, sum totals) bool
	try = func(shard int, used map[string]int, sum totals) bool {
		if shard == shards {
			return len(used) == len(generations) && sum == got
		}
		for _, g := range generations {
			used[g]++
			if try(shard+1, used, sum.plus(t.Generations[g][query][shard])) {
				return true
			}
			if used[g]--; used[g] == 0 {
				delete(used, g)
			}
		}
		return false
	}
	return try(0, map[string]int{}, totals{}), nil
}
