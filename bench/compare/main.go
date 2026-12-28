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
}

type groupResult struct {
	Name    string                     `json:"name"`
	Queries int                        `json:"queries"`
	Summary map[string]harness.Summary `json:"summary"`
	// Throughput is searches per second with one client per core.
	Throughput map[string]float64 `json:"throughput_qps,omitempty"`
}

func run(ctx context.Context, opts options) error {
	if opts.reps < 1 || opts.shards < 1 || opts.maxFiles < 1 || opts.maxLines < 1 {
		return errors.New("--reps, --shards, --max-files and --max-lines must be at least 1")
	}
	if opts.workers == 0 {
		opts.workers = (runtime.NumCPU() + opts.shards - 1) / opts.shards // rounded up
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
		"shards": opts.shards, "workers": opts.workers, "reps": opts.reps, "warmup_rounds": warmupRounds,
		"queries": filepath.Base(opts.queries), "max_files": opts.maxFiles, "max_lines_per_file": opts.maxLines, "throughput_seconds": opts.throughput.Seconds(),
	}}

	l := layout{filepath.Join(harness.DataDir(root), opts.corpus)}
	res.Corpus = &corpusInfo{
		Name: opts.corpus, Repos: repos, MaxFileBytes: harness.MaxFileBytes, ZoektVersion: versions["zoekt"],
	}
	if err := prepare(ctx, l, t, res.Corpus, harness.IngestArgs(root, repos), opts.shards, setup.Cores); err != nil {
		return err
	}
	if total := res.Corpus.Bytes + res.Corpus.Trawl.Bytes + res.Corpus.Zoekt.Bytes; total > setup.RAMBytes*3/4 {
		res.Notes = append(res.Notes, fmt.Sprintf("The files and both indexes take %s, too close to the %s of memory "+
			"for everything to stay cached.", gigabytes(total), gigabytes(setup.RAMBytes)))
	}

	engines, closeEngines, err := startEngines(ctx, l, t, opts, res.Corpus, setup.Cores)
	if err != nil {
		return err
	}
	defer closeEngines()
	for _, e := range engines {
		res.Engines = append(res.Engines, e.name())
	}
	if res.RipgrepStartup, err = ripgrepStartup(ctx, t.rg, setup.Cores); err != nil {
		return err
	}
	if res.Queries, err = measureLatency(ctx, engines, queries, opts.reps); err != nil {
		return err
	}
	if err := checkAgreement(res.Queries); err != nil {
		return err
	}
	if res.Groups, err = summarizeGroups(ctx, engines, queries, res.Queries, opts.throughput, setup.Cores); err != nil {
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

// startEngines starts the servers. ripgrep needs none.
func startEngines(ctx context.Context, l layout, t tools, opts options, corpus *corpusInfo, cores int) ([]engine, func(), error) {
	fmt.Println("starting servers")
	cluster, err := harness.StartCluster(ctx, harness.ClusterConfig{
		BinDir: t.bin, Index: filepath.Join(l.trawl(), "current"), LogDir: l.logs(),
		Replicas: 1, Workers: opts.workers,
		ServerArgs: []string{"--timeout", searchTimeout.String(), "--max-timeout", searchTimeout.String()},
	})
	if err != nil {
		return nil, nil, err
	}
	zoekt, url, err := harness.StartHTTPServer(ctx, l.logs(), "zoekt", nil, "/healthz", t.zoektHTTP,
		func(addr string) []string {
			return []string{"-index", l.zoekt(), "-listen", addr, "-rpc", "-html=false"}
		})
	if err != nil {
		return nil, nil, errors.Join(err, cluster.Close())
	}
	closeAll := func() {
		if err := errors.Join(zoekt.Stop(10*time.Second), cluster.Close()); err != nil {
			fmt.Fprintln(os.Stderr, "compare:", err)
		}
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1024, DisableCompression: true}}
	documents, err := zoektDocuments(ctx, client, url)
	if err == nil && documents != corpus.Files {
		err = fmt.Errorf("Zoekt indexed %d files, not the %d that were exported", documents, corpus.Files)
	}
	if err != nil {
		closeAll()
		return nil, nil, err
	}
	exhaustive, limited := newZoekt(url, client, opts.maxFiles, opts.maxLines)
	return []engine{
		&trawlEngine{client: cluster.Client, maxFiles: opts.maxFiles, maxLines: opts.maxLines},
		exhaustive,
		limited,
		&ripgrepEngine{program: t.rg, dir: l.files(), threads: cores},
	}, closeAll, nil
}

// warmupRounds run every query on every engine without being measured, which
// brings the files and both indexes into the page cache.
const warmupRounds = 2

// measureLatency runs one search at a time. Every round runs all queries on all
// engines in a new random order, so that drift, such as the machine heating
// up, and what the previous search left in the caches affect all alike.
func measureLatency(ctx context.Context, engines []engine, queries []harness.Query, reps int) ([]queryResult, error) {
	type task struct {
		query  int
		engine engine
	}
	var tasks []task
	res := make([]queryResult, len(queries))
	for i, q := range queries {
		res[i] = queryResult{
			Query: q, Answers: map[string]answer{}, Latencies: map[string][]float64{},
			Summary: map[string]harness.Summary{},
		}
		for _, e := range engines {
			tasks = append(tasks, task{i, e})
		}
	}
	durations := make([]map[string][]time.Duration, len(queries))
	for i := range durations {
		durations[i] = map[string][]time.Duration{}
	}
	random := rand.New(rand.NewPCG(1, 2)) // the same order in every run
	for round := range warmupRounds + reps {
		start := time.Now()
		random.Shuffle(len(tasks), func(i, j int) { tasks[i], tasks[j] = tasks[j], tasks[i] })
		for _, t := range tasks {
			name := t.engine.name()
			got, elapsed, err := t.engine.search(ctx, queries[t.query])
			if err != nil {
				return nil, fmt.Errorf("%s, query %s: %w", name, queries[t.query].Name, err)
			}
			// An engine that stops early may find something else each time.
			if before, ok := res[t.query].Answers[name]; ok && before != got && name != "zoekt-limited" {
				return nil, fmt.Errorf("%s, query %s: found %+v, but %+v before", name, queries[t.query].Name, got, before)
			}
			res[t.query].Answers[name] = got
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
	return res, nil
}

// checkAgreement fails if Trawl and ripgrep disagree about any query. Zoekt is
// not checked: it counts matches rather than lines.
func checkAgreement(queries []queryResult) error {
	var wrong []string
	for _, q := range queries {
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
