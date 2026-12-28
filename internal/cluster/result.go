package cluster

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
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

// Problem says why matches from one shard may be missing.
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
	// Generations lists the distinct index builds that answered, sorted. There
	// is more than one while an update is being rolled out, which is normal.
	// Builds with the same number of shards can be mixed, as the shard of a file
	// depends only on its name and that number: no file is missed or counted
	// twice. Replicas from a build with another number are not used at all.
	Generations []string
	// Problems lists the shards whose matches may be missing, by shard number.
	Problems []Problem
}

// Incomplete reports whether matches may be missing.
func (r *Result) Incomplete() bool { return len(r.Problems) > 0 }

// answer is what one shard gave: a response or an error.
type answer[T any] struct {
	resp T
	err  error
}

// merge combines the shards' answers, indexed by shard, and keeps the best
// maxFiles files.
func merge(answers []answer[*trawlv1.SearchResponse], maxFiles int) *Result {
	r := &Result{Stats: &trawlv1.SearchStats{}}
	for shard, a := range answers {
		if a.err != nil {
			r.Problems = append(r.Problems, Problem{shard, a.err})
			continue
		}
		if a.resp.Incomplete {
			r.Problems = append(r.Problems, Problem{shard, ErrPartial})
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
