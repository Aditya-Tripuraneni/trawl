// Command stress tries to break a whole Trawl cluster on this machine, and
// judges every answer it gets while doing so. The right answers are known from
// looking at every line of a generated corpus, for each shard and each of two
// builds of the index, so that an answer is also checked exactly while a shard
// is missing or the index is being replaced.
//
//	overload     far more clients than the cluster can serve
//	crowd        thousands of clients, most of them waiting at any moment
//	disconnects  clients that hang up in the middle of a search
//	swaps        a new index several times a second
//	kills        replicas killed and restarted at random, always leaving one
//	blackouts    the same, but sometimes a shard has no replica left
//	soak         an ordinary load for a long time, to see memory grow
//
// After each of these the cluster must recover by itself: right and complete
// answers to everything, only from the current index, and no goroutines left
// over. The exit status is 1 if anything was not as it should be.
//
//	make engine go && go run ./bench/stress                   some two minutes
//	go run ./bench/stress --only kills --duration 10m
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

type options struct {
	bin      string
	only     string
	duration time.Duration
	files    int
	shards   int
	replicas int
	workers  int
	clients  int
	keepLogs bool
	mixed    bool
}

func main() {
	var opts options
	flag.StringVar(&opts.bin, "bin", "", "directory with trawl-server, trawl-shard and trawl-index (default bin/)")
	flag.StringVar(&opts.only, "only", "", "run only these scenarios, separated by commas")
	flag.DurationVar(&opts.duration, "duration", 15*time.Second, "how long each scenario lasts")
	flag.IntVar(&opts.files, "files", 9000, "files to generate; there are some 3 KB in each")
	flag.IntVar(&opts.shards, "shards", 3, "shards of the index")
	flag.IntVar(&opts.replicas, "replicas", 2, "replicas of each shard")
	flag.IntVar(&opts.workers, "workers", 2, "threads of each shard process")
	flag.IntVar(&opts.clients, "clients", 2000, "clients in the overload; twice as many in the crowd")
	flag.BoolVar(&opts.mixed, "allow-mixed", harness.AllowMixed, "accept answers from two generations if they say so")
	flag.BoolVar(&opts.keepLogs, "keep-logs", false, "keep the servers' logs even if everything is right")
	flag.Parse()
	harness.Main("stress", func(ctx context.Context) error { return run(ctx, opts) })
}

// scenario is a load, what happens to the cluster meanwhile, and which
// outcomes besides right answers are acceptable.
type scenario struct {
	name    string
	load    load
	disrupt []func(context.Context) error
	allowed []outcome
	// slower is how much of the undisturbed rate of right answers has to be
	// left. Clients that are refused must not cost the others their answers.
	slower float64
}

func scenarios(opts options, d *disruptor) []scenario {
	// Enough to keep all threads busy, and few enough not to be refused.
	steady := load{clients: 2 * opts.shards * opts.workers}
	// A replica refuses searches when its queue is full, so a shard can be
	// missing from an answer, or all of them.
	tooMuch := []outcome{incomplete, overloaded, timedOut, unavailable}
	swaps, blackouts := []outcome{}, []outcome{incomplete, unavailable, timedOut}
	if opts.mixed {
		swaps, blackouts = append(swaps, mixed), append(blackouts, mixed, mixedWithGaps)
	}
	return []scenario{
		{name: "calm", load: steady},
		{name: "overload", load: load{clients: opts.clients}, allowed: tooMuch, slower: 0.5},
		{name: "crowd", load: load{clients: 2 * opts.clients, think: 5 * time.Second}, allowed: tooMuch},
		{name: "disconnects", load: load{clients: 200, think: 50 * time.Millisecond, leaveWithin: 30 * time.Millisecond},
			allowed: append([]outcome{left}, tooMuch...)},
		{name: "swaps", load: steady, disrupt: []func(context.Context) error{d.swap}, allowed: swaps},
		{name: "kills", load: steady, disrupt: []func(context.Context) error{d.killWithSpare, d.swap}, allowed: swaps},
		{name: "blackouts", load: steady, disrupt: []func(context.Context) error{d.killAny, d.swap}, allowed: blackouts},
		{name: "soak", load: load{clients: steady.clients, think: 20 * time.Millisecond}},
	}
}

func run(ctx context.Context, opts options) (err error) {
	if opts.replicas < 2 || opts.shards < 1 || opts.workers < 1 || opts.clients < 1 || opts.duration <= 0 {
		return errors.New("need at least 2 replicas, and at least 1 of everything else")
	}
	if opts.bin == "" {
		root, err := harness.Root()
		if err != nil {
			return err
		}
		opts.bin = filepath.Join(root, "bin")
	}
	work, err := os.MkdirTemp("", "trawl-stress-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil || opts.keepLogs {
			fmt.Fprintln(os.Stderr, "logs and index are in", work)
			return
		}
		err = os.RemoveAll(work)
	}()

	start := time.Now()
	generations := makeGenerations(opts.files, opts.shards)
	truth, err := newTruth(opts.shards, generations)
	if err != nil {
		return err
	}
	index, err := buildIndex(ctx, opts.bin, filepath.Join(work, "index"), opts.shards, generations)
	if err != nil {
		return err
	}
	fmt.Printf("two generations of about %d files in %d shards, scanned and indexed in %v\n",
		opts.files, opts.shards, time.Since(start).Round(100*time.Millisecond))

	cluster, err := harness.StartCluster(ctx, harness.ClusterConfig{
		BinDir: opts.bin, Index: index.current(), LogDir: filepath.Join(work, "logs"),
		Replicas: opts.replicas, Workers: opts.workers, ServerArgs: []string{"--cooldown", "1s"},
		ReplicaArgs: func(shard, _ int) []string { return []string{"--previous", index.previous(shard)} },
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cluster.Close()) }()
	return runScenarios(ctx, opts, truth, newDisruptor(cluster, index, generations))
}

func runScenarios(ctx context.Context, opts options, truth *truth, d *disruptor) error {
	all := scenarios(opts, d)
	if err := settle(ctx, truth, d, 0); err != nil {
		return fmt.Errorf("before anything has happened: %w", err)
	}
	idle, err := goroutines(ctx, d)
	if err != nil {
		return err
	}
	only := strings.FieldsFunc(opts.only, func(r rune) bool { return r == ',' })
	for _, name := range only {
		if !slices.ContainsFunc(all, func(s scenario) bool { return s.name == name }) {
			return fmt.Errorf("there is no scenario %q", name)
		}
	}

	var problems []error
	var calm float64
	for _, s := range all {
		if s.name != "calm" && len(only) > 0 && !slices.Contains(only, s.name) {
			continue // calm is what the others are compared with
		}
		errs, rate := s.run(ctx, opts.duration, truth, d, calm)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.name == "calm" {
			calm = rate
		}
		if err := settle(ctx, truth, d, idle); err != nil {
			errs = append(errs, fmt.Errorf("afterwards: %w", err))
		}
		for _, err := range errs {
			fmt.Printf("    PROBLEM: %v\n", err)
			problems = append(problems, fmt.Errorf("%s: %w", s.name, err))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("FAILED\n%w", errors.Join(problems...))
	}
	fmt.Println("PASSED")
	return nil
}

// run returns what went wrong, and the rate of right answers.
func (s scenario) run(ctx context.Context, duration time.Duration, truth *truth, d *disruptor, calm float64) ([]error, float64) {
	fmt.Printf("%s: %d clients for %v\n", s.name, s.load.clients, duration)
	d.reset()
	var memory memory
	background, stop := context.WithCancel(ctx)
	defer stop()
	jobs := append([]func(context.Context) error{func(ctx context.Context) error { return memory.watch(ctx, d) }}, s.disrupt...)
	errs := make([]error, len(jobs))
	var running sync.WaitGroup
	for i, job := range jobs {
		running.Go(func() { errs[i] = job(background) })
	}
	tally, err := s.load.run(ctx, d.cluster.URL, truth, duration)
	stop()
	running.Wait()
	errs = append(errs, err)
	if tally == nil {
		return nonNil(errs), 0
	}

	fmt.Printf("    %v\n    %v\n", tally, &memory)
	if len(s.disrupt) > 0 {
		fmt.Printf("    %v\n", d)
	}
	errs = append(errs, tally.problems(s.allowed)...)
	if rate := tally.perSecond(); rate < s.slower*calm {
		errs = append(errs, fmt.Errorf("only %.0f right answers per second, but %.0f in calm", rate, calm))
	}
	return nonNil(errs), tally.perSecond()
}

func nonNil(errs []error) []error {
	return slices.DeleteFunc(errs, func(err error) bool { return err == nil })
}
