package main

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// maxFiles is how many files every search of this program asks for.
const maxFiles = 5

// queries cost very different amounts: from one lookup to reading every line.
var queries = []harness.Query{
	{Name: "literal", Pattern: "spin_lock(", Literal: true},
	{Name: "in every file", Pattern: "return", Literal: true},
	{Name: "in one file", Pattern: "needle_in_file_321;", Literal: true},
	{Name: "nowhere", Pattern: "not_in_any_file", Literal: true},
	{Name: "regex", Pattern: `static int [a-z_]+_probe\(`},
	{Name: "alternation", Pattern: "kmalloc|kfree|mutex_unlock"},
	{Name: "any case", Pattern: "TODO", CaseInsensitive: true},
	{Name: "anchored", Pattern: `^\}$`},
	{Name: "no trigram", Pattern: `[0-9][0-9]`},
	{Name: "beyond ASCII", Pattern: "größe", CaseInsensitive: true},
}

// totals are the counts that an answer reports.
type totals struct{ files, lines, indexed uint64 }

func (t totals) plus(u totals) totals {
	return totals{t.files + u.files, t.lines + u.lines, t.indexed + u.indexed}
}

// fileTruth is what a query finds in one file.
type fileTruth struct{ lines, first uint32 }

// truth holds the right answers, found by looking at every line of every file.
// It is safe for concurrent use.
type truth struct {
	generations map[string]*generationTruth
	shards      int
}

type generationTruth struct {
	shards [][]totals             // by query, then shard
	files  []map[string]fileTruth // by query, then path

	mu sync.Mutex
	// best holds the files of the first complete answer to each query. The same
	// index must rank them the same way every time, whichever replica answers
	// and however many threads it uses.
	best [][]string
}

func newTruth(shards int, generations [2]generation) (*truth, error) {
	t := &truth{generations: map[string]*generationTruth{}, shards: shards}
	for _, g := range generations {
		gt := &generationTruth{
			shards: make([][]totals, len(queries)),
			files:  make([]map[string]fileTruth, len(queries)),
			best:   make([][]string, len(queries)),
		}
		t.generations[g.name] = gt
		errs := make([]error, len(queries))
		var wg sync.WaitGroup
		cores := make(chan struct{}, max(1, runtime.NumCPU()/4))
		for q := range queries {
			wg.Go(func() {
				cores <- struct{}{}
				defer func() { <-cores }()
				gt.shards[q], gt.files[q], errs[q] = scan(g, queries[q], shards)
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// scan finds the matching lines the slow and obvious way.
func scan(g generation, q harness.Query, shards int) ([]totals, map[string]fileTruth, error) {
	re, err := q.Regexp()
	if err != nil {
		return nil, nil, err
	}
	byShard := make([]totals, shards)
	byPath := map[string]fileTruth{}
	for _, doc := range g.docs {
		var found fileTruth
		number := uint32(0)
		for line := range strings.Lines(doc.content) {
			number++
			if re.MatchString(strings.TrimSuffix(line, "\n")) {
				if found.lines == 0 {
					found.first = number
				}
				found.lines++
			}
		}
		add := totals{indexed: 1}
		if found.lines > 0 {
			byPath[doc.path] = found
			add.files, add.lines = 1, uint64(found.lines)
		}
		byShard[doc.shard] = byShard[doc.shard].plus(add)
	}
	return byShard, byPath, nil
}

// judge says what is wrong with an answer, or nil. An incomplete answer is
// right if it says so and is exact about everything it does cover.
func (t *truth) judge(query int, resp *api.SearchResponse) error {
	if resp.Incomplete != (len(resp.Problems) > 0) {
		return fmt.Errorf("incomplete is %v, with %d problems", resp.Incomplete, len(resp.Problems))
	}
	names := slices.Clone(resp.Generations)
	if len(names) == 0 {
		return errors.New("no generation is named")
	}
	for _, name := range names {
		if t.generations[name] == nil {
			return fmt.Errorf("unknown generation %q", name)
		}
	}
	missing, partial := make([]bool, t.shards), make([]bool, t.shards)
	for _, p := range resp.Problems {
		if p.Shard < 0 || p.Shard >= t.shards || missing[p.Shard] || partial[p.Shard] {
			return fmt.Errorf("odd list of problems: %+v", resp.Problems)
		}
		// A shard that could not search everything reports what it had found by then.
		if strings.HasPrefix(p.Message, "could not search everything") {
			partial[p.Shard] = true
		} else {
			missing[p.Shard] = true
		}
	}
	got := totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched, resp.Stats.FilesTotal}
	if !t.explains(query, names, missing, partial, got) {
		return fmt.Errorf("found %+v, which no combination of %v without %+v gives", got, names, resp.Problems)
	}
	return t.judgeFiles(query, names, resp)
}

// explains reports whether some choice of one generation for each shard that
// answered, using all those named, gives these totals.
func (t *truth) explains(query int, names []string, missing, partial []bool, got totals) bool {
	used := make([]int, len(names))
	var try func(shard int, least, most totals) bool
	try = func(shard int, least, most totals) bool {
		if shard == t.shards {
			return !slices.Contains(used, 0) &&
				least.files <= got.files && got.files <= most.files &&
				least.lines <= got.lines && got.lines <= most.lines &&
				got.indexed == most.indexed
		}
		if missing[shard] {
			return try(shard+1, least, most)
		}
		for i, name := range names {
			all := t.generations[name].shards[query][shard]
			certain := all
			if partial[shard] {
				certain = totals{}
			}
			used[i]++
			ok := try(shard+1, least.plus(certain), most.plus(all))
			used[i]--
			if ok {
				return true
			}
		}
		return false
	}
	return try(0, totals{}, totals{})
}

// judgeFiles checks the files that an answer lists.
func (t *truth) judgeFiles(query int, names []string, resp *api.SearchResponse) error {
	if want := min(resp.Stats.FilesMatched, maxFiles); uint64(len(resp.Files)) != want {
		return fmt.Errorf("lists %d files, not %d", len(resp.Files), want)
	}
	var paths []string
	for i, f := range resp.Files {
		paths = append(paths, f.Path)
		if i > 0 && f.Score > resp.Files[i-1].Score {
			return fmt.Errorf("%s is listed after a file with a lower score", f.Path)
		}
		if len(f.Lines) != 1 {
			return fmt.Errorf("%s has %d lines, not the 1 asked for", f.Path, len(f.Lines))
		}
		got := fileTruth{lines: f.MatchingLines, first: f.Lines[0].Number}
		right := slices.ContainsFunc(names, func(name string) bool {
			want, ok := t.generations[name].files[query][f.Path]
			if resp.Incomplete { // perhaps not all of the file was searched
				return ok && got.lines <= want.lines
			}
			return ok && got == want
		})
		if f.Repo != repoName || !right {
			return fmt.Errorf("wrong about %s/%s: %+v", f.Repo, f.Path, got)
		}
	}
	if resp.Incomplete || len(names) != 1 {
		return nil
	}
	return t.generations[names[0]].sameBest(query, paths)
}

func (g *generationTruth) sameBest(query int, paths []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.best[query] == nil {
		g.best[query] = append([]string{}, paths...)
	}
	if !slices.Equal(g.best[query], paths) {
		return fmt.Errorf("the best files are %q, but were %q before", paths, g.best[query])
	}
	return nil
}
