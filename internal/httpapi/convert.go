package httpapi

import (
	"context"
	"errors"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
)

func toResponse(r *cluster.Result, elapsed time.Duration) *api.SearchResponse {
	files := make([]api.File, len(r.Files))
	for i, f := range r.Files {
		files[i] = toFile(f)
	}
	return &api.SearchResponse{
		Files: files,
		Stats: api.Stats{
			FilesMatched: r.Stats.FilesMatched,
			LinesMatched: r.Stats.LinesMatched,
			FilesScanned: r.Stats.FilesScanned,
			FilesTotal:   r.Stats.FilesTotal,
			EngineMicros: r.Stats.EngineMicros,
		},
		Incomplete:  r.Incomplete(),
		Problems:    toProblems(r.Problems),
		Generations: r.Generations,
		ElapsedMS:   float64(elapsed.Microseconds()) / 1000,
	}
}

func toFile(f *trawlv1.FileMatch) api.File {
	lines := make([]api.Line, len(f.Lines))
	for i, l := range f.Lines {
		text, ranges := toText(l.Text, l.MatchOffsets)
		lines[i] = api.Line{Number: l.LineNumber, Text: text, Ranges: ranges, Truncated: l.Truncated}
	}
	return api.File{
		Repo:          f.Repo,
		Path:          toValid(f.Path),
		Score:         f.Score,
		MatchingLines: f.MatchingLines,
		Lines:         lines,
	}
}

// toProblems leaves out the details, which name hosts of our network. They are
// in the log.
func toProblems(problems []cluster.Problem) []api.Problem {
	var out []api.Problem
	for _, p := range problems {
		message := "could not be reached"
		switch {
		case errors.Is(p.Err, cluster.ErrPartial):
			message = "could not search everything: it ran out of time, or a line was too long for the pattern"
		case errors.Is(p.Err, cluster.ErrMixedGenerations):
			message = "answered from another version than the rest, because the index is being replaced: matches may be missing or counted twice"
		case errors.Is(p.Err, cluster.ErrWrongShard):
			message = "has the wrong part of the index"
		case errors.Is(p.Err, cluster.ErrBusy):
			message = "had too many searches to do"
		case errors.Is(p.Err, context.DeadlineExceeded):
			message = "did not answer in time"
		}
		out = append(out, api.Problem{Shard: p.Shard, Message: message})
	}
	return out
}
