package cluster

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// ErrPartial is the problem of a shard that answered but could not search
// everything: the time ran out, or it left out a line that is too long to be
// searched for so complex a pattern.
var ErrPartial = errors.New("could not search everything: ran out of time, or a line was too long for the pattern")

// ErrBusy is the problem of a shard whose replicas are healthy but have no room
// for another search. Trying again a little later can help.
var ErrBusy = errors.New("too many searches at once")

// ErrWrongShard is the problem of a replica that serves another part of the index
// than the cluster was told. Its answers are never used.
var ErrWrongShard = errors.New("serves the wrong part of the index")

// ErrMixedGenerations is the problem of a shard that answered from another
// generation of the index than most others, because the index is being replaced.
// A line that has moved to another file between the two may be missing, or
// counted twice.
var ErrMixedGenerations = errors.New("answered from another generation of the index")

// InvalidQueryError means that the query itself is wrong, for example a pattern
// that does not parse. Trying again cannot help.
type InvalidQueryError struct {
	Reason string // fit to show to the user
}

func (e *InvalidQueryError) Error() string { return "invalid query: " + e.Reason }

// UnavailableError means that no shard answered.
type UnavailableError struct {
	Problems []Problem
}

func (e *UnavailableError) Error() string {
	var b strings.Builder
	b.WriteString("no shard answered")
	for _, p := range e.Problems {
		fmt.Fprintf(&b, "; %v", p)
	}
	return b.String()
}

// Unwrap lets errors.Is find context.DeadlineExceeded when a shard timed out.
func (e *UnavailableError) Unwrap() []error {
	errs := make([]error, len(e.Problems))
	for i, p := range e.Problems {
		errs[i] = p.Err
	}
	return errs
}

// Problem says why matches from one shard may be missing, or may not fit those
// from the others.
type Problem struct {
	Shard int
	Err   error
}

func (p Problem) String() string { return fmt.Sprintf("shard %d: %v", p.Shard, p.Err) }

// Result is the merged answer of all shards.
type Result struct {
	// Files are ordered as the protocol says: by score, best first, then by
	// repository and path.
	Files []*trawlv1.FileMatch
	// Stats are summed over the shards that answered.
	Stats *trawlv1.SearchStats
	// Generations lists the distinct generations of the index that answered,
	// sorted. If there is more than one, some Problems are ErrMixedGenerations.
	Generations []string
	// Problems lists what may be wrong with the answer, by shard number. A shard
	// can have two.
	Problems []Problem
}

// Incomplete reports whether matches may be missing, or counted twice because
// of ErrMixedGenerations.
func (r *Result) Incomplete() bool { return len(r.Problems) > 0 }

// answer is what one shard gave: a response or an error.
type answer[T any] struct {
	resp T
	err  error
}

// commonest returns the generation that most shards answered from. If several
// are equal, it is the first by name.
func commonest(answers []answer[*trawlv1.SearchResponse]) string {
	shards := make(map[string]int)
	for _, a := range answers {
		if a.err == nil {
			shards[a.resp.Generation]++
		}
	}
	best := ""
	for _, g := range slices.Sorted(maps.Keys(shards)) {
		if shards[g] > shards[best] {
			best = g
		}
	}
	return best
}

// merge combines the shards' answers, indexed by shard, and keeps the best
// maxFiles files.
func merge(answers []answer[*trawlv1.SearchResponse], maxFiles int) *Result {
	r := &Result{Stats: &trawlv1.SearchStats{}}
	generation := commonest(answers)
	for shard, a := range answers {
		if a.err != nil {
			r.Problems = append(r.Problems, Problem{shard, a.err})
			continue
		}
		if a.resp.Incomplete {
			r.Problems = append(r.Problems, Problem{shard, ErrPartial})
		}
		if a.resp.Generation != generation {
			r.Problems = append(r.Problems, Problem{shard, ErrMixedGenerations})
		}
		r.Files = append(r.Files, a.resp.Files...)
		r.Generations = append(r.Generations, a.resp.Generation)
		stats := a.resp.GetStats()
		r.Stats.FilesMatched += stats.GetFilesMatched()
		r.Stats.LinesMatched += stats.GetLinesMatched()
		r.Stats.FilesScanned += stats.GetFilesScanned()
		r.Stats.FilesTotal += stats.GetFilesTotal()
		r.Stats.EngineMicros += stats.GetEngineMicros()
	}
	r.Generations = distinct(r.Generations)
	slices.SortFunc(r.Files, compareFiles)
	r.Files = r.Files[:min(len(r.Files), maxFiles)]
	return r
}

func compareFiles(a, b *trawlv1.FileMatch) int {
	return cmp.Or(
		cmp.Compare(b.Score, a.Score),
		cmp.Compare(a.Repo, b.Repo),
		bytes.Compare(a.Path, b.Path),
	)
}

func distinct(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}
