package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

// measureOneAtATime gives each tool the machine for itself: it prepares its
// data, measures, and deletes the data before the next one starts. So the disk
// never holds more than one index, and no tool's files push another's out of
// memory. The price is that the tools do not take turns, so a change of the
// machine's speed over time would not affect them alike.
func measureOneAtATime(ctx context.Context, l layout, t tools, opts options, res *results, queries []harness.Query,
	ingestArgs []string, warmupRounds int,
) error {
	info := res.Corpus
	if err := os.RemoveAll(l.dir); err != nil {
		return err
	}
	defer func() { warn(os.RemoveAll(l.dir)) }()
	res.Queries = newQueryResults(queries)
	var engines []engine
	measure := func(reps, warmupRounds int, limit time.Duration, tool ...engine) error {
		engines = append(engines, tool...)
		return measureLatency(ctx, tool, res.Queries, warmupRounds, reps, limit)
	}

	if err := buildTrawl(ctx, l, t, info, ingestArgs, opts.shards); err != nil {
		return err
	}
	trawl, closeTrawl, err := startTrawl(ctx, l, t, opts)
	if err != nil {
		return err
	}
	// At the same time a round for warming up.
	if err = checkAnswers(ctx, trawl, queries, opts.limit); err == nil {
		err = measure(opts.reps, max(warmupRounds-1, 0), opts.limit, trawl)
	}
	closeTrawl()
	if err != nil {
		return err
	}
	if err := os.RemoveAll(l.trawl()); err != nil {
		return err
	}

	if err := export(ctx, l, t, info, ingestArgs); err != nil {
		return err
	}
	ripgrep := &ripgrepEngine{program: t.rg, dir: l.files(), threads: opts.cores}
	if warmupRounds > 0 {
		// Every query reads all files, so one is enough to warm up.
		if _, _, err := ripgrep.search(ctx, queries[0]); err != nil {
			return err
		}
	}
	reps := opts.ripgrepReps
	if reps == 0 {
		reps = opts.reps
	}
	// Without the limit, because its answers are what Trawl's are checked against.
	if err := measure(reps, 0, 0, ripgrep); err != nil {
		return err
	}
	// Before Zoekt, whose part takes longest.
	if err := checkAgreement(res.Queries); err != nil {
		return err
	}

	if err := buildZoekt(ctx, l, t, info, opts.cores, true); err != nil {
		return err
	}
	zoekt, closeZoekt, err := startZoekt(ctx, l, t, opts, info)
	if err != nil {
		return err
	}
	err = measure(opts.reps, warmupRounds, opts.limit, zoekt...)
	closeZoekt()
	if err != nil {
		return err
	}

	res.Engines = []string{"trawl", "zoekt", "zoekt-limited", "ripgrep"}
	res.Notes = append(res.Notes, "One tool was measured after the other, each with the machine for itself.")
	for _, data := range []struct {
		what  string
		bytes int64
	}{{"The files, which ripgrep reads,", info.Bytes}, {"Trawl's index", info.Trawl.Bytes}, {"Zoekt's index", info.Zoekt.Bytes}} {
		if data.bytes > res.Setup.RAMBytes*3/4 {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: %s, too much for the %d GB of memory to keep all of it cached.",
				data.what, gigabytes(data.bytes), res.Setup.RAMBytes>>30))
		}
	}
	if slices.ContainsFunc(res.Queries, func(q queryResult) bool { return len(q.GaveUp) > 0 }) {
		res.Notes = append(res.Notes, fmt.Sprintf("A search was given up after %v and counts as having taken that long. "+
			"The table of all queries marks these with \">\".", opts.limit))
	}
	// The servers are gone by now, so throughput is not measured.
	res.Groups, err = summarizeGroups(ctx, engines, queries, res.Queries, 0, opts.cores)
	return err
}
