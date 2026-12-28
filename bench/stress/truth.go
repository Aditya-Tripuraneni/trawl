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

// blame is what the problems of an answer say about one shard.
type blame struct {
	late  bool // it ran out of time, and reports what it had found by then
	other bool // something else: it is missing, or answered from another generation
}

func (t *truth) blames(problems []api.Problem) ([]blame, error) {
	blames := make([]blame, t.shards)
	for _, p := range problems {
		if p.Shard < 0 || p.Shard >= t.shards {
			return nil, fmt.Errorf("odd list of problems: %+v", problems)
		}
		found := &blames[p.Shard].other
		if strings.HasPrefix(p.Message, "could not search everything") {
			found = &blames[p.Shard].late
		}
		if *found {
			return nil, fmt.Errorf("odd list of problems: %+v", problems)
		}
		*found = true
	}
	return blames, nil
}

// judge returns what an answer is, or an error that says what is wrong with it.
// An incomplete answer is right if it says so and is exact about everything it
// does cover. So is one from both generations, but only if it says so.
func (t *truth) judge(query int, resp *api.SearchResponse) (outcome, error) {
	if resp.Incomplete != (len(resp.Problems) > 0) {
		return wrong, fmt.Errorf("incomplete is %v, with %d problems", resp.Incomplete, len(resp.Problems))
	}
	names := resp.Generations
	if len(names) == 0 {
		return wrong, errors.New("no generation is named")
	}
	for _, name := range names {
		if t.generations[name] == nil {
			return wrong, fmt.Errorf("unknown generation %q", name)
		}
	}
	if len(names) > 1 && !resp.Incomplete {
		return wrong, fmt.Errorf("combines %v without saying so", names)
	}
	blames, err := t.blames(resp.Problems)
	if err != nil {
		return wrong, err
	}
	got := totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched, resp.Stats.FilesTotal}
	gaps := !t.explains(query, names, blames, got, false)
	if gaps && !t.explains(query, names, blames, got, true) {
		return wrong, fmt.Errorf("found %+v, which no combination of %v with %+v gives", got, names, resp.Problems)
	}
	late := slices.ContainsFunc(blames, func(b blame) bool { return b.late })
	if err := t.judgeFiles(query, resp, late); err != nil {
		return wrong, err
	}
	switch {
	case len(names) > 1 && gaps:
		return mixedWithGaps, nil
	case len(names) > 1:
		return mixed, nil
	case resp.Incomplete:
		return incomplete, nil
	}
	return right, nil
}

// explains reports whether these totals are right if the search was meant for
// one of the generations named, and all of them were used. Without gaps, every
// shard must have answered in full.
//
// It does not go by the wording of a problem: a shard that is blamed may be
// missing or have answered from another generation, and one that is not blamed
// has to have answered from the generation that was meant.
func (t *truth) explains(query int, names []string, blames []blame, got totals, gaps bool) bool {
	return slices.ContainsFunc(names, func(meant string) bool {
		used := make([]int, len(names))
		var try func(shard int, least, most totals) bool
		try = func(shard int, least, most totals) bool {
			if shard == t.shards {
				return !slices.Contains(used, 0) &&
					least.files <= got.files && got.files <= most.files &&
					least.lines <= got.lines && got.lines <= most.lines &&
					got.indexed == most.indexed
			}
			b := blames[shard]
			if gaps && b == (blame{other: true}) && try(shard+1, least, most) {
				return true
			}
			if b.late && !gaps {
				return false
			}
			for i, name := range names {
				if (name != meant) != b.other {
					continue
				}
				all := t.generations[name].shards[query][shard]
				certain := all
				if b.late {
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
	})
}

// judgeFiles checks the files that an answer lists. If a shard ran out of time,
// it may not have searched all of a file.
func (t *truth) judgeFiles(query int, resp *api.SearchResponse, late bool) error {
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
		right := slices.ContainsFunc(resp.Generations, func(name string) bool {
			want, ok := t.generations[name].files[query][f.Path]
			if late {
				return ok && got.lines <= want.lines
			}
			return ok && got == want
		})
		if f.Repo != repoName || !right {
			return fmt.Errorf("wrong about %s/%s: %+v", f.Repo, f.Path, got)
		}
	}
	if resp.Incomplete {
		return nil
	}
	return t.generations[resp.Generations[0]].sameBest(query, paths)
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
