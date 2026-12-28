// Command failover checks that Trawl keeps its promises while servers die. It
// runs a cluster on this machine, sends a steady stream of searches, and checks
// every single answer:
//
//   - While one replica of a shard is killed, no search fails, none is marked
//     incomplete, and every total is right.
//   - While a shard has no replica left, answers still come and every one of
//     them is marked incomplete, naming that shard.
//   - After a restart, answers are complete again.
//   - Restarting every shard process one after another, as an update does, is
//     not noticed by any search.
//
// It exits with status 1 if any of this is not so, and is the system test:
//
//	go run ./bench/failover                        a small corpus made on the spot
//	go run ./bench/failover --index DIR/current    an existing index
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

type options struct {
	index    string
	queries  string
	shards   int
	replicas int
	qps      float64
	phase    time.Duration
	keepLogs bool
}

func main() {
	var opts options
	flag.StringVar(&opts.index, "index", "", "index to serve, a directory with manifest.json (default: index a small generated repository)")
	flag.StringVar(&opts.queries, "queries", "", "query set for --index (default bench/queries.jsonl)")
	flag.IntVar(&opts.shards, "shards", 3, "shards of the generated index")
	flag.IntVar(&opts.replicas, "replicas", 2, "replicas of each shard")
	flag.Float64Var(&opts.qps, "qps", 200, "searches to send per second")
	flag.DurationVar(&opts.phase, "phase", 2*time.Second, "how long to watch each situation")
	flag.BoolVar(&opts.keepLogs, "keep-logs", false, "keep the servers' logs even if everything is right")
	flag.Parse()
	harness.Main("failover", func(ctx context.Context) error { return run(ctx, opts) })
}

func run(ctx context.Context, opts options) (err error) {
	if opts.replicas < 2 || opts.shards < 1 || opts.qps <= 0 || opts.phase <= 0 {
		return errors.New("need at least 2 replicas, 1 shard, and a positive --qps and --phase")
	}
	root, err := harness.Root()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "trawl-failover-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil || opts.keepLogs {
			fmt.Fprintln(os.Stderr, "logs are in", filepath.Join(work, "logs"))
			return
		}
		err = os.RemoveAll(work)
	}()

	bin := filepath.Join(root, "bin")
	var queries []harness.Query
	var truth []totals
	if opts.index == "" {
		opts.index, queries, truth, err = generate(ctx, bin, work, opts.shards)
	} else {
		if opts.queries == "" {
			opts.queries = filepath.Join(root, "bench", "queries.jsonl")
		}
		queries, err = harness.LoadQueries(opts.queries)
	}
	if err != nil {
		return err
	}

	cluster, err := harness.StartCluster(ctx, harness.ClusterConfig{
		BinDir: bin, Index: opts.index, LogDir: filepath.Join(work, "logs"), Replicas: opts.replicas,
		// The default is 5s, and the test would mostly wait for it to pass.
		ServerArgs: []string{"--cooldown", "1s"},
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cluster.Close()) }()

	c := newChecker(cluster.Client, queries, opts.qps)
	if err := c.learn(ctx, truth); err != nil {
		return err
	}
	return scenario(ctx, cluster, c, opts.phase)
}

// scenario takes the cluster through its failures while searches keep coming.
func scenario(ctx context.Context, cluster *harness.Cluster, c *checker, phase time.Duration) error {
	stop := c.start(ctx)
	defer stop()
	victim := cluster.Replicas[0]
	var problems []error
	watch := func(what string, want expectation, during func() error) error {
		seen, err := c.watch(ctx, phase, want, during)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		fmt.Printf("%-52s %s\n", what, seen)
		if err := seen.problem(); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", what, err))
		}
		return nil
	}

	steps := []struct {
		what   string
		want   expectation
		during func() error // happens while searches are being checked
	}{
		{"all replicas up", complete(), nil},
		{"one replica of shard 0 killed", complete(), func() error { victim[0].Kill(); return nil }},
	}
	for _, s := range steps {
		if err := watch(s.what, s.want, s.during); err != nil {
			return err
		}
	}

	// Searches under way when the last replica dies may go either way, so
	// checking starts with the first one sent after that.
	for _, r := range victim[1:] {
		r.Kill()
	}
	if err := watch("every replica of shard 0 killed", missing(0), nil); err != nil {
		return err
	}

	restarted := time.Now()
	for _, r := range victim {
		if err := r.Restart(ctx); err != nil {
			return fmt.Errorf("restart: %w", err)
		}
	}
	healthy := time.Now()
	if err := c.waitComplete(ctx, 30*time.Second); err != nil {
		return fmt.Errorf("after the restart: %w", err)
	}
	fmt.Printf("recovered: shard healthy %v after the restart, answers complete %v later\n",
		healthy.Sub(restarted).Round(time.Millisecond), time.Since(healthy).Round(time.Millisecond))
	if err := watch("restarted", complete(), nil); err != nil {
		return err
	}

	err := watch("every shard process restarted, one at a time", complete(), func() error {
		for shard, replicas := range cluster.Replicas {
			for i, r := range replicas {
				if err := r.Stop(15 * time.Second); err != nil {
					return err
				}
				before, err := answers(ctx, cluster, shard, i)
				if err != nil {
					return err
				}
				if err := r.Restart(ctx); err != nil {
					return err
				}
				// The query server must have noticed that this one is back
				// before the next goes away. In Kubernetes, it has the time
				// because a shard server goes on answering for a while after it
				// was told to stop.
				if err := waitReady(ctx, cluster, shard, i, before); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("FAILED\n%w", errors.Join(problems...))
	}
	fmt.Println("PASSED")
	return nil
}

// waitReady waits until the query server has used a restarted replica again.
func waitReady(ctx context.Context, cluster *harness.Cluster, shard, replica int, before float64) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		answered, err := answers(ctx, cluster, shard, replica)
		if err != nil {
			return err
		}
		if answered > before {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the query server does not use replica %d of shard %d again after its restart", replica, shard)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// answers returns how many searches a replica has answered so far.
func answers(ctx context.Context, cluster *harness.Cluster, shard, replica int) (float64, error) {
	m, err := cluster.ReadMetrics(ctx)
	if err != nil {
		return 0, err
	}
	return m.Sum("trawl_replica_search_seconds_count",
		fmt.Sprintf("shard=%q", fmt.Sprint(shard)), fmt.Sprintf("replica=%q", cluster.Replicas[shard][replica].Addr)), nil
}
