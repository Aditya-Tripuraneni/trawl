// Command tail measures what backup requests do for the slowest searches while
// one replica has hiccups: 8 shards with 2 replicas each on this machine, a
// share of the searches on one replica held up, and the same load with backup
// requests off and on.
//
//	go run ./bench/tail
//
// trawl-load sends the load on a fixed schedule and measures from the moment a
// search was due, so a slow answer cannot hide the ones that queue behind it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

type options struct {
	Corpus   string  `json:"corpus"`
	Shards   int     `json:"shards"`
	Replicas int     `json:"replicas"`
	Workers  int     `json:"workers_per_replica"`
	QPS      float64 `json:"qps"`
	Seconds  float64 `json:"seconds_per_run"`
	Rounds   int     `json:"rounds"`
	Groups   string  `json:"query_groups"`

	DelayMS       int     `json:"delay_ms"`
	DelayFraction float64 `json:"delay_fraction"`
	Budget        float64 `json:"backup_budget"`
	Rehearsal     bool    `json:"rehearsal"`

	out string
}

func main() {
	var opts options
	flag.StringVar(&opts.Corpus, "corpus", "linux", "which corpus of corpora.tsv to search")
	flag.IntVar(&opts.Shards, "shards", 8, "shards")
	flag.IntVar(&opts.Replicas, "replicas", 2, "replicas of each shard")
	// All replicas and trawl-load share this machine. A replica has one thread
	// more than this for small searches, so with 8 shards one search can already
	// use 16. At 100 searches a second they overlapped so often that on 15 cores
	// trawl-load sent 1% of them 2 to 3 ms late; at 50 a second, or with 4 shards,
	// less than 0.1 ms. That was the only reason for these two defaults;
	// latencies and the gain from backups had no part in it.
	flag.IntVar(&opts.Workers, "workers", 1, "threads of each replica, which its searches share")
	flag.Float64Var(&opts.QPS, "qps", 50, "searches to send per second")
	flag.Float64Var(&opts.Seconds, "seconds", 60, "how long to measure each run")
	flag.IntVar(&opts.Rounds, "rounds", 3, "how often to repeat each pair of runs")
	// Searches that take long by themselves would hide the hiccups.
	flag.StringVar(&opts.Groups, "groups", "rare-literal,common-literal,regex-with-literal,alternation,case-insensitive,no-match",
		"groups of queries to send")
	flag.IntVar(&opts.DelayMS, "delay-ms", 200, "how long the slow replica holds up a search")
	// Trawl sends a backup once a shard takes longer than 95% of its recent
	// searches did. Half of the shard's searches go to the slow replica, so
	// with more than a tenth of those delayed, that limit would itself be the
	// delay.
	flag.Float64Var(&opts.DelayFraction, "delay-fraction", 0.05, "share of the slow replica's searches that it holds up")
	// By definition 5% of searches take longer than the 95th percentile, and the
	// hiccups add up to another 2.5% on their shard. Written out rather than left
	// to the server's default, so that results say what they were measured with.
	flag.Float64Var(&opts.Budget, "budget", 0.10, "backup requests allowed, as a fraction of searches")
	flag.BoolVar(&opts.Rehearsal, "rehearsal", false,
		"go on when the machine is too busy to send searches on time, and mark the report as not to be used")
	flag.StringVar(&opts.out, "out", "", "where to write results, without extension (default bench/results/DATE-tail)")
	flag.Parse()
	harness.Main("tail", func(ctx context.Context) error { return run(ctx, opts) })
}

// loadReport holds the fields used of trawl-load's JSON output.
type loadReport struct {
	Sent       int `json:"sent"`
	Incomplete int `json:"incomplete"`
	Errors     int `json:"errors"`
	Latency    struct {
		P50  float64 `json:"p50"`
		P99  float64 `json:"p99"`
		P999 float64 `json:"p99_9"`
		Max  float64 `json:"max"`
	} `json:"latency_ms"`
	ErrorMessages []struct {
		Message string `json:"message"`
	} `json:"error_messages"`
	Generator struct {
		FellBehind bool    `json:"fell_behind"`
		LagP99MS   float64 `json:"lag_p99_ms"`
		HeldBack   int     `json:"held_back"`
	} `json:"generator"`
}

type result struct {
	Slow    bool `json:"one_replica_slow"`
	Backups bool `json:"backup_requests"`
	Round   int  `json:"round"`
	loadReport
	// BackupsSent is relative to the requests that the shards get anyway: one
	// per search and shard.
	BackupsSent float64 `json:"backups_sent"`
	BackupWins  float64 `json:"backup_wins"`
	// BackupsPutOff counts how often a backup was due but there was no budget
	// for it. The server then tries again, so one search can count repeatedly.
	BackupsPutOff float64 `json:"backups_put_off"`
	Extra         float64 `json:"extra_requests_fraction"`
}

func run(ctx context.Context, opts options) error {
	if opts.Replicas < 2 || opts.Shards < 1 || opts.Rounds < 1 || opts.QPS <= 0 || opts.Seconds <= 0 || opts.Budget <= 0 {
		return errors.New("need at least 2 replicas, 1 shard, 1 round, and a positive --qps, --seconds and --budget")
	}
	root, err := harness.Root()
	if err != nil {
		return err
	}
	if err := harness.RequireRelease(root); err != nil {
		return err
	}
	setup, err := harness.DescribeSetup(root)
	if err != nil {
		return err
	}
	repos, err := harness.LoadCorpus(root, opts.Corpus)
	if err != nil {
		return err
	}
	work := filepath.Join(harness.DataDir(root), "tail-"+opts.Corpus)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	queryFile, err := writeQueries(root, work, strings.Split(opts.Groups, ","))
	if err != nil {
		return err
	}

	fmt.Println("building the index")
	bin, index := filepath.Join(root, "bin"), filepath.Join(work, "index")
	if err := os.RemoveAll(index); err != nil {
		return err
	}
	ingest := exec.CommandContext(ctx, filepath.Join(bin, "trawl-ingest"),
		append(harness.IngestArgs(root, repos), "--shards", strconv.Itoa(opts.Shards), "--out", index)...)
	if out, err := ingest.CombinedOutput(); err != nil {
		return fmt.Errorf("trawl-ingest: %w\n%s", err, out)
	}

	e := &experiment{opts: opts, bin: bin, queries: queryFile, cluster: harness.ClusterConfig{
		BinDir: bin, Index: filepath.Join(index, "current"), LogDir: filepath.Join(work, "logs"),
		Replicas: opts.Replicas, Workers: opts.Workers,
	}}
	// First as a reference, with no slow replica.
	if err := e.measure(ctx, false); err != nil {
		return err
	}
	if err := e.measure(ctx, true); err != nil {
		return err
	}

	if opts.out == "" {
		opts.out = filepath.Join(root, "bench", "results", setup.Date+"-tail")
	}
	if err := os.MkdirAll(filepath.Dir(opts.out), 0o755); err != nil {
		return err
	}
	content, err := json.MarshalIndent(struct {
		Setup   harness.Setup  `json:"setup"`
		Options options        `json:"options"`
		Repos   []harness.Repo `json:"repos"`
		Results []result       `json:"results"`
	}{setup, opts, repos, e.results}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(opts.out+".json", append(content, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(opts.out+".md", []byte(report(setup, opts, repos, e.results)), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s.md and .json\n", opts.out)
	return nil
}

// writeQueries writes the queries of the given groups to a file for trawl-load.
func writeQueries(root, work string, groups []string) (string, error) {
	queries, err := harness.LoadQueries(filepath.Join(root, "bench", "queries.jsonl"))
	if err != nil {
		return "", err
	}
	known := harness.Groups(queries)
	for _, g := range groups {
		if !slices.Contains(known, g) {
			return "", fmt.Errorf("no query group %q; there are %s", g, strings.Join(known, ", "))
		}
	}
	var b strings.Builder
	for _, q := range queries {
		if !slices.Contains(groups, q.Group) {
			continue
		}
		line, err := json.Marshal(q)
		if err != nil {
			return "", err
		}
		b.Write(append(line, '\n'))
	}
	path := filepath.Join(work, "queries.jsonl")
	return path, os.WriteFile(path, []byte(b.String()), 0o644)
}

type experiment struct {
	opts    options
	bin     string
	queries string
	cluster harness.ClusterConfig
	results []result
}

// measure runs the load with backup requests off and on in turn, so that a
// change of the machine's speed over time affects both.
func (e *experiment) measure(ctx context.Context, slow bool) (err error) {
	cfg := e.cluster
	if slow {
		cfg.ReplicaArgs = func(shard, replica int) []string {
			if shard != 0 || replica != 0 {
				return nil
			}
			return []string{
				"--inject-delay-ms", strconv.Itoa(e.opts.DelayMS),
				"--inject-delay-fraction", fmt.Sprint(e.opts.DelayFraction),
			}
		}
	}
	budget := func(backups bool) []string {
		if !backups {
			return []string{"--backup-budget", "0"}
		}
		return []string{"--backup-budget", fmt.Sprint(e.opts.Budget)}
	}
	cfg.ServerArgs = budget(false)
	cluster, err := harness.StartCluster(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cluster.Close()) }()

	for round := range e.opts.Rounds {
		for _, backups := range []bool{false, true} {
			// A new server for each run, so that its counters start at zero.
			if err := cluster.RestartServer(ctx, budget(backups)); err != nil {
				return err
			}
			r := result{Slow: slow, Backups: backups, Round: round + 1}
			if err := e.load(ctx, cluster, &r); err != nil {
				return err
			}
			e.results = append(e.results, r)
			fmt.Printf("slow replica %-5v  backups %-5v  p50 %.1f  p99 %.1f  p99.9 %.1f ms  extra requests %.2f%%\n",
				slow, backups, r.Latency.P50, r.Latency.P99, r.Latency.P999, 100*r.Extra)
		}
	}
	return nil
}

func (e *experiment) load(ctx context.Context, cluster *harness.Cluster, r *result) error {
	cmd := exec.CommandContext(ctx, filepath.Join(e.bin, "trawl-load"),
		"--server", cluster.URL, "--queries", e.queries, "--json",
		"--qps", fmt.Sprint(e.opts.QPS), "--seed", strconv.Itoa(r.Round),
		"--warmup", "10s", "--duration", time.Duration(e.opts.Seconds*float64(time.Second)).String())
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("trawl-load: %w", err)
	}
	if err := json.Unmarshal(out, &r.loadReport); err != nil {
		return fmt.Errorf("trawl-load: %w", err)
	}
	if r.Errors > 0 || r.Incomplete > 0 {
		return fmt.Errorf("%d searches failed and %d were incomplete, so the latencies mean nothing: %+v",
			r.Errors, r.Incomplete, r.ErrorMessages)
	}
	if r.Generator.FellBehind && !e.opts.Rehearsal {
		return fmt.Errorf("trawl-load fell behind its schedule (p99 %.2f ms late, %d held back); lower --qps",
			r.Generator.LagP99MS, r.Generator.HeldBack)
	}
	m, err := cluster.ReadMetrics(ctx)
	if err != nil {
		return err
	}
	searches := m.Sum("trawl_searches_total")
	if searches == 0 {
		return errors.New("the server's metrics count no searches")
	}
	r.BackupsSent, r.BackupWins = m.Sum("trawl_backup_requests_total"), m.Sum("trawl_backup_wins_total")
	r.BackupsPutOff = m.Sum("trawl_backups_over_budget_total")
	r.Extra = r.BackupsSent / (searches * float64(e.opts.Shards))
	return nil
}

func report(setup harness.Setup, opts options, repos []harness.Repo, results []result) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	p("# Backup requests while one replica has hiccups\n\n")
	if opts.Rehearsal {
		late := 0
		for _, r := range results {
			if r.Generator.FellBehind {
				late++
			}
		}
		p("**A rehearsal on a busy machine: do not use these numbers.** In %d of the %d runs, searches were sent late.\n\n", late, len(results))
	}
	p("Generated by `bench/tail`; the raw numbers are in the JSON file beside this one.\n\n")
	p("%d shards with %d replicas each on one machine (%s, %d cores, %s), Trawl %s", opts.Shards, opts.Replicas,
		setup.CPU, setup.Cores, setup.OS, setup.Commit[:12])
	if setup.Modified {
		p(" with uncommitted changes")
	}
	p(", %s. Corpus:", setup.Date)
	for _, r := range repos {
		p(" %s %s", r.Name, r.Tag)
	}
	p(".\n\n%g searches per second on a fixed schedule for %g s per run, measured from the moment each was due. "+
		"Query groups: %s.\n\n", opts.QPS, opts.Seconds, strings.ReplaceAll(opts.Groups, ",", ", "))
	p("The slow replica is one of the two of shard 0. It holds up %g%% of its searches for %d ms. "+
		"For each shard, backup requests are limited to %g%% of searches, plus two a second and a burst of ten.\n\n", 100*opts.DelayFraction, opts.DelayMS, 100*opts.Budget)
	p("| Slow replica | Backup requests | Round | Searches | p50 ms | p99 ms | p99.9 ms | max ms | Extra requests to shards | Backups put off for lack of budget |\n")
	p("|---|---|--:|--:|--:|--:|--:|--:|--:|--:|\n")
	word := map[bool]string{true: "yes", false: "no"}
	for _, r := range results {
		p("| %s | %s | %d | %d | %.1f | %.1f | %.1f | %.1f | %.2f%% | %.0f |\n", word[r.Slow], word[r.Backups], r.Round,
			r.Sent, r.Latency.P50, r.Latency.P99, r.Latency.P999, r.Latency.Max, 100*r.Extra, r.BackupsPutOff)
	}
	p("\nA p99.9 rests on the slowest 0.1%% of a run: of %d searches, that is %d.\n", results[0].Sent, max(1, results[0].Sent/1000))
	return b.String()
}
