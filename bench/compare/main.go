// Command compare measures Trawl, ripgrep and Zoekt on the same files and the
// same queries, and checks that Trawl finds exactly the lines ripgrep finds.
//
//	go run ./bench/compare --corpus linux
//
// It is written in Go because a Go client adds only some tens of microseconds
// to a request, so that answers under a millisecond can be told apart.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

type options struct {
	corpus     string
	queries    string
	shards     int
	workers    int
	reps       int
	maxFiles   int
	maxLines   int
	throughput time.Duration
	out        string
	rg         string
	cores      int
	rehearsal  bool

	oneAtATime  bool
	ripgrepReps int
	limit       time.Duration
	checkOnly   bool
}

func main() {
	var opts options
	flag.StringVar(&opts.corpus, "corpus", "linux", "which corpus of corpora.tsv to search; fetch.sh must have fetched it")
	flag.StringVar(&opts.queries, "queries", "", "query set (default bench/queries.jsonl)")
	flag.IntVar(&opts.shards, "shards", 4, "Trawl shards, by default as many as trawl-ingest makes")
	flag.IntVar(&opts.workers, "workers", 0, "threads of each shard process, which one search can use all of (default: the cores divided among the shards)")
	flag.IntVar(&opts.reps, "reps", 20, "how often to run every query on every engine")
	flag.IntVar(&opts.maxFiles, "max-files", 50, "files to return per search")
	flag.IntVar(&opts.maxLines, "max-lines", 10, "lines to return per file")
	flag.DurationVar(&opts.throughput, "throughput", 5*time.Second, "how long to measure throughput per group and engine; 0 skips it")
	flag.StringVar(&opts.out, "out", "", "where to write results, without extension (default bench/results/DATE-CORPUS, plus the name of another query set)")
	flag.StringVar(&opts.rg, "rg", "", "ripgrep program (default: the first rg in PATH)")
	flag.IntVar(&opts.cores, "cores", runtime.NumCPU(), "cores for each engine to use, and clients to measure throughput with")
	flag.BoolVar(&opts.rehearsal, "rehearsal", false,
		"check that everything works and all counts agree: no warm-up, and the report is marked as not to be used")
	flag.BoolVar(&opts.oneAtATime, "one-at-a-time", false,
		"measure one tool after the other and delete the data of each before the next, for a corpus that is too large to keep all of it")
	flag.IntVar(&opts.ripgrepReps, "ripgrep-reps", 0, "with --one-at-a-time, how often to run every query on ripgrep (default: as --reps)")
	flag.DurationVar(&opts.limit, "limit", 0, "with --one-at-a-time, give up on a search of Trawl or Zoekt after this long, and report that")
	flag.BoolVar(&opts.checkOnly, "check-only", false,
		"only build Trawl's index, see whether it answers every query completely, and delete it again")
	flag.Parse()
	harness.Main("compare", func(ctx context.Context) error { return run(ctx, opts) })
}

// results is everything that is written to the JSON file.
type results struct {
	Setup    harness.Setup     `json:"setup"`
	Versions map[string]string `json:"versions"`
	Options  map[string]any    `json:"options"`
	Corpus   *corpusInfo       `json:"corpus"`
	// RipgrepStartup is ripgrep on an empty directory: what it spends before
	// it reads the first file.
	RipgrepStartup harness.Summary `json:"ripgrep_startup"`
	Engines        []string        `json:"engines"`
	Queries        []queryResult   `json:"queries"`
	Groups         []groupResult   `json:"groups"`
	Notes          []string        `json:"notes"`
}

type queryResult struct {
	harness.Query
	Answers   map[string]answer          `json:"answers"`
	Latencies map[string][]float64       `json:"latencies_ms"` // in the order measured
	Summary   map[string]harness.Summary `json:"summary"`
	// GaveUp names the engines that took longer than the limit. Their latency is
	// recorded as the limit.
	GaveUp []string `json:"gave_up,omitempty"`
}

type groupResult struct {
	Name    string                     `json:"name"`
	Queries int                        `json:"queries"`
	Summary map[string]harness.Summary `json:"summary"`
	// Throughput is searches per second with one client per core.
	Throughput map[string]float64 `json:"throughput_qps,omitempty"`
}

func run(ctx context.Context, opts options) error {
	if opts.reps < 1 || opts.shards < 1 || opts.maxFiles < 1 || opts.maxLines < 1 || opts.cores < 1 {
		return errors.New("--reps, --shards, --cores, --max-files and --max-lines must be at least 1")
	}
	if opts.workers == 0 {
		opts.workers = (opts.cores + opts.shards - 1) / opts.shards // rounded up
	}
	if opts.cores < runtime.NumCPU() {
		// For Zoekt, trawl-server and trawl-ingest, which are started from here.
		if err := os.Setenv("GOMAXPROCS", strconv.Itoa(opts.cores)); err != nil {
			return err
		}
	}
	warmupRounds := 2
	if opts.rehearsal {
		warmupRounds = 0
	}
	root, err := harness.Root()
	if err != nil {
		return err
	}
	if err := harness.RequireRelease(root); err != nil {
		return err
	}
	if opts.queries == "" {
		opts.queries = filepath.Join(root, "bench", "queries.jsonl")
	}
	queries, err := harness.LoadQueries(opts.queries)
	if err != nil {
		return err
	}
	repos, err := harness.LoadCorpus(root, opts.corpus)
	if err != nil {
		return err
	}
	t, versions, err := findTools(root, opts.rg)
	if err != nil {
		return err
	}
	setup, err := harness.DescribeSetup(root)
	if err != nil {
		return err
	}
	res := &results{Setup: setup, Versions: versions, Options: map[string]any{
		"shards": opts.shards, "workers": opts.workers, "cores": opts.cores, "rehearsal": opts.rehearsal, "reps": opts.reps, "warmup_rounds": warmupRounds,
		"queries": filepath.Base(opts.queries), "max_files": opts.maxFiles, "max_lines_per_file": opts.maxLines, "throughput_seconds": opts.throughput.Seconds(),
		"one_at_a_time": opts.oneAtATime, "ripgrep_reps": opts.ripgrepReps, "limit_seconds": opts.limit.Seconds(),
	}}

	l := layout{filepath.Join(harness.DataDir(root), opts.corpus)}
	res.Corpus = &corpusInfo{
		Name: opts.corpus, Repos: repos, MaxFileBytes: harness.MaxFileBytes, ZoektVersion: versions["zoekt"],
	}
	ingestArgs := harness.IngestArgs(root, repos)
	if opts.checkOnly {
		defer func() { warn(os.RemoveAll(l.trawl())) }()
		if err := buildTrawl(ctx, l, t, res.Corpus, ingestArgs, opts.shards); err != nil {
			return err
		}
		return checkTrawl(ctx, l, t, opts, queries)
	}
	if res.RipgrepStartup, err = ripgrepStartup(ctx, t.rg, opts.cores); err != nil {
		return err
	}
	if opts.oneAtATime {
		err = measureOneAtATime(ctx, l, t, opts, res, queries, ingestArgs, min(warmupRounds, 1))
	} else {
		err = measureTogether(ctx, l, t, opts, res, queries, ingestArgs, warmupRounds)
	}
	if err != nil {
		return err
	}

	if opts.out == "" {
		name := setup.Date + "-" + opts.corpus
		if set := strings.TrimSuffix(filepath.Base(opts.queries), ".jsonl"); set != "queries" {
			name += "-" + strings.TrimPrefix(set, "queries-")
		}
		opts.out = filepath.Join(root, "bench", "results", name)
	}
	if err := os.MkdirAll(filepath.Dir(opts.out), 0o755); err != nil {
		return err
	}
	if err := writeJSON(opts.out+".json", res); err != nil {
		return err
	}
	if err := os.WriteFile(opts.out+".md", []byte(report(res)), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s.md and .json\n", opts.out)
	return nil
}

// measureTogether keeps everything ready and runs all tools in turn, which is
// the fairest way.
func measureTogether(ctx context.Context, l layout, t tools, opts options, res *results, queries []harness.Query,
	ingestArgs []string, warmupRounds int,
) error {
	if err := buildTrawl(ctx, l, t, res.Corpus, ingestArgs, opts.shards); err != nil {
		return err
	}
	// Now rather than after the preparations of the others, which take long.
	if err := checkTrawl(ctx, l, t, opts, queries); err != nil {
		return err
	}
	if err := prepareOthers(ctx, l, t, res.Corpus, ingestArgs, opts.cores); err != nil {
		return err
	}
	if total := res.Corpus.Bytes + res.Corpus.Trawl.Bytes + res.Corpus.Zoekt.Bytes; total > res.Setup.RAMBytes*3/4 {
		res.Notes = append(res.Notes, fmt.Sprintf("The files and both indexes take %s, too close to the %d GB of memory "+
			"for everything to stay cached.", gigabytes(total), res.Setup.RAMBytes>>30))
	}
	fmt.Println("starting servers")
	trawl, closeTrawl, err := startTrawl(ctx, l, t, opts)
	if err != nil {
		return err
	}
	defer closeTrawl()
	zoekt, closeZoekt, err := startZoekt(ctx, l, t, opts, res.Corpus)
	if err != nil {
		return err
	}
	defer closeZoekt()
	engines := append([]engine{trawl}, zoekt...)
	engines = append(engines, &ripgrepEngine{program: t.rg, dir: l.files(), threads: opts.cores})
	for _, e := range engines {
		res.Engines = append(res.Engines, e.name())
	}
	res.Queries = newQueryResults(queries)
	if err := measureLatency(ctx, engines, res.Queries, warmupRounds, opts.reps, 0); err != nil {
		return err
	}
	if err := checkAgreement(res.Queries); err != nil {
		return err
	}
	res.Groups, err = summarizeGroups(ctx, engines, queries, res.Queries, opts.throughput, opts.cores)
	return err
}

func findTools(root, rg string) (tools, map[string]string, error) {
	t := tools{
		bin:        filepath.Join(root, "bin"),
		rg:         rg,
		zoektIndex: filepath.Join(root, "data", "tools", "zoekt-index"),
		zoektHTTP:  filepath.Join(root, "data", "tools", "zoekt-webserver"),
	}
	if t.rg == "" {
		var err error
		if t.rg, err = exec.LookPath("rg"); err != nil {
			return t, nil, err
		}
	}
	versions := map[string]string{}
	out, err := exec.Command(t.rg, "--version").Output()
	if err != nil {
		return t, nil, fmt.Errorf("%s: %w", t.rg, err)
	}
	versions["ripgrep"], _, _ = strings.Cut(strings.TrimPrefix(string(out), "ripgrep "), "\n")
	if versions["zoekt"], err = harness.ModuleVersion(t.zoektHTTP); err != nil {
		return t, nil, fmt.Errorf("%w (bench/run.sh installs Zoekt)", err)
	}
	return t, versions, nil
}

func startTrawl(ctx context.Context, l layout, t tools, opts options) (engine, func(), error) {
	cluster, err := harness.StartCluster(ctx, harness.ClusterConfig{
		BinDir: t.bin, Index: filepath.Join(l.trawl(), "current"), LogDir: l.logs(),
		Replicas: 1, Workers: opts.workers,
		ServerArgs: []string{"--timeout", searchTimeout.String(), "--max-timeout", searchTimeout.String()},
	})
	if err != nil {
		return nil, nil, err
	}
	return &trawlEngine{client: cluster.Client, maxFiles: opts.maxFiles, maxLines: opts.maxLines},
		func() { warn(cluster.Close()) }, nil
}

// startZoekt returns the two ways to ask Zoekt; see newZoekt.
func startZoekt(ctx context.Context, l layout, t tools, opts options, corpus *corpusInfo) ([]engine, func(), error) {
	zoekt, url, err := harness.StartHTTPServer(ctx, l.logs(), "zoekt", nil, "/healthz", t.zoektHTTP,
		func(addr string) []string {
			return []string{"-index", l.zoekt(), "-listen", addr, "-rpc", "-html=false"}
		})
	if err != nil {
		return nil, nil, err
	}
	stop := func() { warn(zoekt.Stop(10 * time.Second)) }
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1024, DisableCompression: true}}
	if err := waitForZoekt(ctx, client, url, corpus.Files, zoekt.Exited()); err != nil {
		stop()
		return nil, nil, err
	}
	exhaustive, limited := newZoekt(url, client, opts.maxFiles, opts.maxLines)
	return []engine{exhaustive, limited}, stop, nil
}

func warn(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
	}
}

func newQueryResults(queries []harness.Query) []queryResult {
	res := make([]queryResult, len(queries))
	for i, q := range queries {
		res[i] = queryResult{
			Query: q, Answers: map[string]answer{}, Latencies: map[string][]float64{},
			Summary: map[string]harness.Summary{},
		}
	}
	return res
}

// measureLatency runs one search at a time and adds what it measures to res.
// Every round runs all queries on all engines in a new random order, so that
// drift, such as the machine heating up, and what the previous search left in
// the caches affect all alike. The warm-up rounds are not measured; they bring
// the files and the indexes into the page cache.
//
// A search that takes longer than limit, unless that is 0, is given up and
// counts as having taken that long. That query is not tried on that engine again.
func measureLatency(ctx context.Context, engines []engine, res []queryResult, warmupRounds, reps int, limit time.Duration) error {
	type task struct {
		query  int
		engine engine
	}
	var tasks []task
	for i := range res {
		for _, e := range engines {
			tasks = append(tasks, task{i, e})
		}
	}
	durations := make([]map[string][]time.Duration, len(res))
	for i := range durations {
		durations[i] = map[string][]time.Duration{}
	}
	random := rand.New(rand.NewPCG(1, 2)) // the same order in every run
	for round := range warmupRounds + reps {
		start := time.Now()
		random.Shuffle(len(tasks), func(i, j int) { tasks[i], tasks[j] = tasks[j], tasks[i] })
		for _, t := range tasks {
			name, q := t.engine.name(), &res[t.query]
			if slices.Contains(q.GaveUp, name) {
				continue
			}
			got, elapsed, err := searchWithin(ctx, t.engine, q.Query, limit)
			if errors.Is(err, errGaveUp) {
				fmt.Printf("%s took more than %v for query %s\n", name, limit, q.Name)
				q.GaveUp = append(q.GaveUp, name)
				durations[t.query][name] = slices.Repeat([]time.Duration{limit}, reps)
				delete(q.Answers, name)
				continue
			}
			if err != nil {
				return fmt.Errorf("%s, query %s: %w", name, q.Name, err)
			}
			// An engine that stops early may find something else each time.
			if before, ok := q.Answers[name]; ok && before != got && name != "zoekt-limited" {
				return fmt.Errorf("%s, query %s: found %+v, but %+v before", name, q.Name, got, before)
			}
			q.Answers[name] = got
			if round >= warmupRounds {
				durations[t.query][name] = append(durations[t.query][name], elapsed)
			}
		}
		if round < warmupRounds {
			fmt.Printf("warm-up round %d of %d: %.0f s\n", round+1, warmupRounds, time.Since(start).Seconds())
		} else {
			fmt.Printf("round %d of %d: %.0f s\n", round-warmupRounds+1, reps, time.Since(start).Seconds())
		}
	}
	for i := range res {
		for name, d := range durations[i] {
			for _, latency := range d {
				res[i].Latencies[name] = append(res[i].Latencies[name], harness.Millis(latency))
			}
			res[i].Summary[name] = harness.Summarize(d)
		}
	}
	return nil
}

// checkTrawl starts Trawl's servers just to see whether they answer every query.
func checkTrawl(ctx context.Context, l layout, t tools, opts options, queries []harness.Query) error {
	trawl, closeTrawl, err := startTrawl(ctx, l, t, opts)
	if err != nil {
		return err
	}
	defer closeTrawl()
	return checkAnswers(ctx, trawl, queries, opts.limit)
}

// checkAnswers runs every query once and names all that fail, which includes
// incomplete answers. A search that takes longer than limit, unless that is 0,
// is not a failure, but is named too.
func checkAnswers(ctx context.Context, e engine, queries []harness.Query, limit time.Duration) error {
	var failed []string
	var slowest time.Duration
	var slowestQuery string
	for _, q := range queries {
		_, elapsed, err := searchWithin(ctx, e, q, limit)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errGaveUp):
			fmt.Printf("%s took more than %v for query %s\n", e.name(), limit, q.Name)
			elapsed = limit
		case err != nil:
			failed = append(failed, fmt.Sprintf("  %s: %q: %v", q.Name, q.Pattern, err))
		}
		if elapsed > slowest {
			slowest, slowestQuery = elapsed, q.Name
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s does not answer %d of %d queries:\n%s", e.name(), len(failed), len(queries), strings.Join(failed, "\n"))
	}
	fmt.Printf("%s answers all %d queries; the slowest is %s with %.0f ms\n", e.name(), len(queries), slowestQuery, harness.Millis(slowest))
	return nil
}

var errGaveUp = errors.New("took longer than the limit")

func searchWithin(ctx context.Context, e engine, q harness.Query, limit time.Duration) (answer, time.Duration, error) {
	if limit == 0 {
		return e.search(ctx, q)
	}
	limited, cancel := context.WithTimeoutCause(ctx, limit, errGaveUp)
	defer cancel()
	got, elapsed, err := e.search(limited, q)
	if err != nil && errors.Is(context.Cause(limited), errGaveUp) {
		err = errGaveUp
	}
	return got, elapsed, err
}

// checkAgreement fails if Trawl and ripgrep disagree about any query. Zoekt is
// not checked: it counts matches rather than lines.
func checkAgreement(queries []queryResult) error {
	var wrong []string
	for _, q := range queries {
		if slices.Contains(q.GaveUp, "trawl") {
			continue // no answer to check; the report shows that it was given up
		}
		if trawl, rg := q.Answers["trawl"], q.Answers["ripgrep"]; trawl != rg {
			wrong = append(wrong, fmt.Sprintf("  %s: %q: trawl found %d lines in %d files, ripgrep %d lines in %d files",
				q.Name, q.Pattern, trawl.Lines, trawl.Files, rg.Lines, rg.Files))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("WRONG RESULTS for %d of %d queries, so nothing was written:\n%s",
			len(wrong), len(queries), strings.Join(wrong, "\n"))
	}
	return nil
}

func summarizeGroups(ctx context.Context, engines []engine, queries []harness.Query, measured []queryResult,
	throughput time.Duration, clients int,
) ([]groupResult, error) {
	var groups []groupResult
	for _, name := range harness.Groups(queries) {
		g := groupResult{Name: name, Summary: map[string]harness.Summary{}, Throughput: map[string]float64{}}
		var members []harness.Query
		all := map[string][]time.Duration{}
		for _, q := range measured {
			if q.Group != name {
				continue
			}
			members = append(members, q.Query)
			for engine, latencies := range q.Latencies {
				for _, ms := range latencies {
					all[engine] = append(all[engine], time.Duration(ms*float64(time.Millisecond)))
				}
			}
		}
		g.Queries = len(members)
		for engine, latencies := range all {
			g.Summary[engine] = harness.Summarize(latencies)
		}
		for _, e := range engines {
			// Every ripgrep process already uses all cores.
			if throughput == 0 || e.name() == "ripgrep" {
				continue
			}
			qps, err := measureThroughput(ctx, e, members, clients, throughput)
			if err != nil {
				return nil, fmt.Errorf("throughput of %s, group %s: %w", e.name(), name, err)
			}
			g.Throughput[e.name()] = qps
			fmt.Printf("throughput of %s, %s: %.1f searches/s\n", e.name(), name, qps)
		}
		groups = append(groups, g)
	}
	return groups, nil
}

// measureThroughput keeps clients searches running for the given time, taking
// the queries in turn, and returns how many finished per second.
func measureThroughput(ctx context.Context, e engine, queries []harness.Query, clients int, d time.Duration) (float64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	next, finished := 0, 0
	var last time.Time
	start := time.Now()
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			for time.Since(start) < d && ctx.Err() == nil {
				mu.Lock()
				q := queries[next%len(queries)]
				next++
				mu.Unlock()
				if _, _, err := e.search(ctx, q); err != nil {
					cancel(fmt.Errorf("query %s: %w", q.Name, err))
					return
				}
				mu.Lock()
				finished++
				last = time.Now()
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return 0, err
	}
	// Searches started in time are counted even if they end late, so the time
	// they took counts too.
	return float64(finished) / last.Sub(start).Seconds(), nil
}

func ripgrepStartup(ctx context.Context, program string, threads int) (harness.Summary, error) {
	dir, err := os.MkdirTemp("", "trawl-bench-")
	if err != nil {
		return harness.Summary{}, err
	}
	defer os.RemoveAll(dir)
	rg := &ripgrepEngine{program: program, dir: dir, threads: threads}
	var latencies []time.Duration
	for range 50 {
		_, elapsed, err := rg.search(ctx, harness.Query{Pattern: "x", Literal: true})
		if err != nil {
			return harness.Summary{}, fmt.Errorf("ripgrep on an empty directory: %w", err)
		}
		latencies = append(latencies, elapsed)
	}
	return harness.Summarize(slices.Clip(latencies)), nil
}
