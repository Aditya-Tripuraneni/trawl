package cluster_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster/shardtest"
)

// connect returns a cluster over the given network with the default settings,
// changed by the options.
func connect(t *testing.T, network *shardtest.Network, shards string, options ...func(*cluster.Config)) *cluster.Cluster {
	t.Helper()
	topology, err := cluster.ParseTopology(shards)
	if err != nil {
		t.Fatal(err)
	}
	network.Place(topology)
	cfg := cluster.DefaultConfig(topology)
	cfg.Dial = network.Dial
	for _, option := range options {
		option(&cfg)
	}
	c, err := cluster.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return c
}

func backupAfter(d time.Duration, budget float64) func(*cluster.Config) {
	return func(cfg *cluster.Config) {
		cfg.Backup.MinDelay, cfg.Backup.MaxDelay = d, d
		cfg.Backup.Budget = budget
	}
}

func noBackups(cfg *cluster.Config) { cfg.Backup.Budget = 0 }

func file(repo, path string, score float64) *trawlv1.FileMatch {
	return &trawlv1.FileMatch{Repo: repo, Path: []byte(path), Score: score, MatchingLines: 1}
}

func answer(files ...*trawlv1.FileMatch) *trawlv1.SearchResponse {
	n := uint64(len(files))
	return &trawlv1.SearchResponse{
		Files:      files,
		Generation: "g1",
		Stats:      &trawlv1.SearchStats{FilesMatched: n, LinesMatched: n},
	}
}

func names(files []*trawlv1.FileMatch) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "%s/%s ", f.Repo, f.Path)
	}
	return strings.TrimSpace(b.String())
}

var foo = &trawlv1.SearchRequest{Pattern: "foo"}

func TestSearchMerges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(&trawlv1.SearchResponse{
			Files:      []*trawlv1.FileMatch{file("r2", "a", 5), file("r1", "b", 3), file("r1", "\xff", 1)},
			Stats:      &trawlv1.SearchStats{FilesMatched: 3, LinesMatched: 30, FilesScanned: 7, FilesTotal: 100, EngineMicros: 11},
			Generation: "g1",
		}))
		network.Start("b:1", nil, shardtest.Answer(&trawlv1.SearchResponse{
			Files:      []*trawlv1.FileMatch{file("r1", "z", 5), file("r1", "a", 3), file("r1", "c", 1)},
			Stats:      &trawlv1.SearchStats{FilesMatched: 900, LinesMatched: 1000, FilesScanned: 950, FilesTotal: 101, EngineMicros: 13},
			Generation: "g1",
		}))
		c := connect(t, network, "a:1;b:1")

		got, err := c.Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if want := "r1/z r2/a r1/a r1/b r1/c r1/\xff"; names(got.Files) != want {
			t.Errorf("order: got %q, want %q", names(got.Files), want)
		}
		if got.Incomplete() {
			t.Errorf("incomplete: %v", got.Problems)
		}
		if want := []string{"g1"}; !slices.Equal(got.Generations, want) {
			t.Errorf("generations: got %v, want %v", got.Generations, want)
		}
		s := got.Stats
		if s.FilesMatched != 903 || s.LinesMatched != 1030 || s.FilesScanned != 957 || s.FilesTotal != 201 || s.EngineMicros != 24 {
			t.Errorf("stats are not the sums over shards: %v", s)
		}

		// Truncation keeps the best files over all shards and leaves totals alone.
		got, err = c.Search(t.Context(), &trawlv1.SearchRequest{Pattern: "foo", MaxFiles: 3})
		if err != nil {
			t.Fatal(err)
		}
		if want := "r1/z r2/a r1/a"; names(got.Files) != want {
			t.Errorf("truncated: got %q, want %q", names(got.Files), want)
		}
		if got.Stats.FilesMatched != 903 {
			t.Errorf("truncation changed the total to %d", got.Stats.FilesMatched)
		}
	})
}

func TestSearchAppliesTheDefaultFileLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		for shard := range 2 {
			var files []*trawlv1.FileMatch
			for i := range 40 {
				files = append(files, file("r", fmt.Sprintf("%d-%02d", shard, i), 1))
			}
			network.Start(fmt.Sprintf("s%d:1", shard), nil, shardtest.Answer(answer(files...)))
		}
		got, err := connect(t, network, "s0:1;s1:1").Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 50 {
			t.Errorf("got %d files, want the protocol's default of 50", len(got.Files))
		}
	})
}

func TestBackupBeatsASlowReplica(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Whichever replica is asked first hangs, so the choice of replica does
		// not matter.
		var calls atomic.Int32
		loserStopped := make(chan struct{})
		search := func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			if calls.Add(1) == 1 {
				defer close(loserStopped)
				return shardtest.Hang(ctx, req)
			}
			return answer(file("r", "a", 1)), nil
		}
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, search)
		network.Start("b:1", nil, search)
		registry := prometheus.NewRegistry()
		c := connect(t, network, "a:1,b:1", backupAfter(20*time.Millisecond, 0.05),
			func(cfg *cluster.Config) { cfg.Metrics = registry })

		start := time.Now()
		got, err := c.Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 20*time.Millisecond {
			t.Errorf("took %v, want the 20ms before the backup was sent", elapsed)
		}
		if got.Incomplete() || len(got.Files) != 1 {
			t.Errorf("got %v, want the backup's complete answer", got)
		}
		synctest.Wait()
		select {
		case <-loserStopped:
		default:
			t.Error("the slow replica was not told to stop")
		}
		want := `
# HELP trawl_backup_requests_total Backup requests sent because a replica was slow.
# TYPE trawl_backup_requests_total counter
trawl_backup_requests_total{shard="0"} 1
# HELP trawl_backup_wins_total Backup requests that answered first.
# TYPE trawl_backup_wins_total counter
trawl_backup_wins_total{shard="0"} 1
# HELP trawl_replicas_in_cooldown Replicas avoided because they failed several times in a row.
# TYPE trawl_replicas_in_cooldown gauge
trawl_replicas_in_cooldown{shard="0"} 0
`
		if err := testutil.GatherAndCompare(registry, strings.NewReader(want),
			"trawl_backup_requests_total", "trawl_backup_wins_total", "trawl_replicas_in_cooldown"); err != nil {
			t.Error(err)
		}
	})
}

// A search on a hanging replica whose backup is due while the budget happens to
// be used up must get one later, not wait for its deadline.
func TestStuckSearchGetsABackupOnceTheBudgetAllows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		slow := shardtest.Delay(50*time.Millisecond, shardtest.Answer(answer()))
		a := network.Start("a:1", nil, slow)
		b := network.Start("b:1", nil, slow)
		c := connect(t, network, "a:1,b:1", backupAfter(10*time.Millisecond, 0.1))
		for range 50 { // uses up the budget
			if _, err := c.Search(t.Context(), foo); err != nil {
				t.Fatal(err)
			}
		}

		a.SetSearch(shardtest.Hang)
		b.SetSearch(shardtest.Answer(answer()))
		var searches sync.WaitGroup
		const total, checked = 500, 400
		for i := range total {
			searches.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				start := time.Now()
				got, err := c.Search(ctx, foo)
				if i >= checked {
					return // too few searches follow to pay for a backup
				}
				if err != nil || got.Incomplete() {
					t.Errorf("got %v, %v; want a complete answer", got, err)
				}
				if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
					t.Errorf("took %v although a good replica was free all the time", elapsed)
				}
			})
			time.Sleep(10 * time.Millisecond)
		}
		searches.Wait()
	})
}

func TestBackupDelayIsLearntFromPastSearches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		usual := shardtest.Delay(5*time.Millisecond, shardtest.Answer(answer()))
		a, b := network.Start("a:1", nil, usual), network.Start("b:1", nil, usual)
		c := connect(t, network, "a:1,b:1", func(cfg *cluster.Config) {
			cfg.Backup.MaxDelay = time.Hour
			cfg.Backup.Budget = 1 // so that only the delay matters
		})
		for range 100 {
			if _, err := c.Search(t.Context(), foo); err != nil {
				t.Fatal(err)
			}
		}

		synctest.Wait() // for cancelled backups that are still on their way to a shard
		var calls atomic.Int32
		firstHangs := func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			if calls.Add(1) == 1 {
				return shardtest.Hang(ctx, req)
			}
			return usual(ctx, req)
		}
		a.SetSearch(firstHangs)
		b.SetSearch(firstHangs)
		start := time.Now()
		if _, err := c.Search(t.Context(), foo); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Millisecond {
			t.Errorf("took %v, want the usual 5ms before the backup and 5ms for its answer", elapsed)
		}
	})
}

// A replica that stalls on many of its searches. The backups must not make the
// delay before the next backup longer, and no search may be left waiting because
// the others used up the budget. A healthy search takes 10 to 12 ms.
func TestBackupDelayWithAReplicaThatOftenStalls(t *testing.T) {
	usual := func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
		return shardtest.Delay(10*time.Millisecond+rand.N(2*time.Millisecond), shardtest.Answer(answer()))(ctx, req)
	}
	stall := shardtest.Delay(200*time.Millisecond, usual)
	const noLimit = 10 * time.Second // the deadline: only that every search gets its answer
	for _, tc := range []struct {
		name   string
		stall  shardtest.SearchFunc
		share  float64 // of the searches on one of the two replicas
		budget float64
		p95    time.Duration // the highest allowed
	}{
		{"within the default budget", stall, 0.05, 0.1, 15 * time.Millisecond},
		{"more often than the percentile leaves out", stall, 0.2, 1, 30 * time.Millisecond},
		{"more often than the budget allows", stall, 0.2, 0.1, noLimit},
		{"hangs more often than the budget allows", shardtest.Hang, 0.2, 0.1, noLimit},
		{"always hangs", shardtest.Hang, 1, 0.1, 15 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := shardtest.NewNetwork(t)
				network.Start("a:1", nil, usual)
				b := network.Start("b:1", nil, usual)
				c := connect(t, network, "a:1,b:1", func(cfg *cluster.Config) { cfg.Backup.Budget = tc.budget })

				load := func(d time.Duration) (p95 time.Duration) {
					var mu sync.Mutex
					var took []time.Duration
					var searches sync.WaitGroup
					for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
						searches.Go(func() {
							ctx, cancel := context.WithTimeout(t.Context(), noLimit)
							defer cancel()
							start := time.Now()
							if got, err := c.Search(ctx, foo); err != nil || got.Incomplete() {
								t.Errorf("got %v, %v; want a complete answer", got, err)
							}
							mu.Lock()
							defer mu.Unlock()
							took = append(took, time.Since(start))
						})
					}
					searches.Wait()
					slices.Sort(took)
					return took[len(took)*95/100]
				}

				load(20 * time.Second) // to learn the usual delay
				b.SetSearch(func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
					if rand.Float64() < tc.share {
						return tc.stall(ctx, req)
					}
					return usual(ctx, req)
				})
				load(time.Minute) // long enough for the delay to run away
				if p95 := load(30 * time.Second); p95 > tc.p95 {
					t.Errorf("the 95th percentile is %v, want at most %v", p95, tc.p95)
				}
			})
		})
	}
}

// Two replicas that take turns to stand still for a while. Backups hide that, but
// only as long as neither of them is in cooldown when the other one stops.
func TestPausesDoNotLeadToACooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const every, pause = 10 * time.Second, 2 * time.Second
		replica := func(phase time.Duration) shardtest.SearchFunc {
			begin := time.Now().Add(phase - every)
			return func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
				left := max(pause-time.Since(begin)%every, 0)
				return shardtest.Delay(left+10*time.Millisecond, shardtest.Answer(answer()))(ctx, req)
			}
		}
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, replica(0))
		network.Start("b:1", nil, replica(pause+2*time.Second))
		registry := prometheus.NewRegistry()
		c := connect(t, network, "a:1,b:1", func(cfg *cluster.Config) { cfg.Metrics = registry })
		var searches sync.WaitGroup
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			searches.Go(func() {
				if got, err := c.Search(t.Context(), foo); err != nil || got.Incomplete() {
					t.Errorf("got %v, %v; want a complete answer", got, err)
				}
			})
			if n := gauge(t, registry, "trawl_replicas_in_cooldown"); n != 0 {
				t.Fatalf("%v replicas in cooldown", n)
			}
		}
		searches.Wait()
	})
}

// A backup to a replica that is known to fail would waste the budget, and its
// failure would extend the replica's cooldown.
func TestNoBackupToACoolingReplica(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		bad := network.Start("bad:1", nil, shardtest.Fail(codes.Internal, "broken"))
		network.Start("slow:1", nil, shardtest.Delay(100*time.Millisecond, shardtest.Answer(answer())))
		c := connect(t, network, "bad:1,slow:1", backupAfter(time.Millisecond, 1), func(cfg *cluster.Config) {
			cfg.CooldownAfter = 3
			cfg.Cooldown = time.Hour
		})
		for range 100 {
			if _, err := c.Search(t.Context(), foo); err != nil {
				t.Fatal(err)
			}
		}
		if n := bad.Calls(); n != 3 {
			t.Errorf("the failing replica got %d requests, want none after the first 3", n)
		}
	})
}

func TestBackupsCanBeSwitchedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		slow := shardtest.Delay(time.Second, shardtest.Answer(answer()))
		a, b := network.Start("a:1", nil, slow), network.Start("b:1", nil, slow)
		c := connect(t, network, "a:1,b:1", backupAfter(time.Millisecond, 0))
		if _, err := c.Search(t.Context(), foo); err != nil {
			t.Fatal(err)
		}
		if n := a.Calls() + b.Calls(); n != 1 {
			t.Errorf("sent %d requests, want 1", n)
		}
	})
}

func TestBackupsStayWithinBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		slow := shardtest.Delay(10*time.Millisecond, shardtest.Answer(answer()))
		a, b := network.Start("a:1", nil, slow), network.Start("b:1", nil, slow)
		c := connect(t, network, "a:1,b:1", backupAfter(time.Millisecond, 0.1))
		start := time.Now()

		// Every search is slow enough to want a backup.
		const searches = 500
		for range searches {
			if _, err := c.Search(t.Context(), foo); err != nil {
				t.Fatal(err)
			}
		}
		backups := a.Calls() + b.Calls() - searches
		if most := searches/10 + 10 + 2*int(time.Since(start).Seconds()+1); backups < searches/10 || backups > most {
			t.Errorf("sent %d backups for %d searches, want a tenth, plus a burst and two a second: at most %d", backups, searches, most)
		}
	})
}

func TestFailover(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Unavailable, codes.ResourceExhausted, codes.Internal, codes.Unknown, codes.Aborted, codes.Unimplemented,
	} {
		t.Run(code.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				search := func(context.Context, *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
					if calls.Add(1) == 1 {
						return nil, status.Error(code, "broken")
					}
					return answer(file("r", "a", 1)), nil
				}
				network := shardtest.NewNetwork(t)
				network.Start("a:1", nil, search)
				network.Start("b:1", nil, search)

				start := time.Now()
				got, err := connect(t, network, "a:1,b:1").Search(t.Context(), foo)
				if err != nil {
					t.Fatal(err)
				}
				if got.Incomplete() || len(got.Files) != 1 {
					t.Errorf("got %v, want a complete answer", got)
				}
				if elapsed := time.Since(start); elapsed != 0 {
					t.Errorf("failover waited %v", elapsed)
				}
			})
		})
	}
}

func TestFailoverWhenConnectionIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(answer(file("r", "a", 1))))
		c := connect(t, network, "a:1,nobody:1", noBackups)
		for range 50 {
			got, err := c.Search(t.Context(), foo)
			if err != nil {
				t.Fatal(err)
			}
			if got.Incomplete() {
				t.Fatalf("incomplete with a good replica left: %v", got.Problems)
			}
		}
	})
}

func TestReplicaRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		ok := shardtest.Answer(answer())
		only := network.Start("a:1", nil, ok)
		c := connect(t, network, "a:1")
		if _, err := c.Search(t.Context(), foo); err != nil {
			t.Fatal(err)
		}
		only.Stop()
		if _, err := c.Search(t.Context(), foo); err == nil {
			t.Fatal("search succeeded with every replica gone")
		}
		time.Sleep(10 * time.Minute) // long enough for an unbounded back-off to grow
		network.Start("a:1", nil, ok)
		time.Sleep(5 * time.Second)
		if _, err := c.Search(t.Context(), foo); err != nil {
			t.Errorf("still failing 5s after the replica came back: %v", err)
		}
	})
}

func TestCooldownAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		ok := shardtest.Answer(answer())
		bad := network.Start("bad:1", nil, shardtest.Fail(codes.Internal, "broken"))
		network.Start("good:1", nil, ok)
		c := connect(t, network, "bad:1,good:1", noBackups, func(cfg *cluster.Config) {
			cfg.CooldownAfter = 3
			cfg.Cooldown = 10 * time.Second
		})
		searchMany := func() {
			t.Helper()
			for range 100 {
				got, err := c.Search(t.Context(), foo)
				if err != nil {
					t.Fatal(err)
				}
				if got.Incomplete() {
					t.Fatalf("incomplete: %v", got.Problems)
				}
			}
		}

		searchMany()
		if n := bad.Calls(); n != 3 {
			t.Errorf("a failing replica was called %d times, want 3 and then none", n)
		}
		time.Sleep(10 * time.Second)
		searchMany()
		if n := bad.Calls(); n != 4 {
			t.Errorf("%d calls after the cooldown, want one trial on top of 3", n)
		}
		bad.SetSearch(ok)
		time.Sleep(10 * time.Second)
		searchMany()
		if n := bad.Calls(); n < 20 {
			t.Errorf("only %d calls after recovery: the replica was not let back in", n)
		}
	})
}

// A replica that has no room is healthy. Avoiding it, or asking twice as often,
// would make an overload worse.
func TestBusyReplicasAreNotPushedFurther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		busy := shardtest.Fail(codes.ResourceExhausted, "too many searches")
		a, b := network.Start("a:1", nil, busy), network.Start("b:1", nil, busy)
		registry := prometheus.NewRegistry()
		c := connect(t, network, "a:1,b:1", backupAfter(time.Second, 0.1), func(cfg *cluster.Config) {
			cfg.CooldownAfter = 3
			cfg.Cooldown = time.Hour
			cfg.Metrics = registry
		})

		const searches = 500
		for range searches {
			if _, err := c.Search(t.Context(), foo); !errors.Is(err, cluster.ErrBusy) {
				t.Fatalf("got error %v, want ErrBusy", err)
			}
		}
		if n := a.Calls() + b.Calls(); n > searches+searches/10+10 {
			t.Errorf("%d requests for %d searches, want at most a tenth more plus a small burst", n, searches)
		}
		const cooling = `
			# HELP trawl_replicas_in_cooldown Replicas avoided because they failed several times in a row.
			# TYPE trawl_replicas_in_cooldown gauge
			trawl_replicas_in_cooldown{shard="0"} 0
		`
		if err := testutil.GatherAndCompare(registry, strings.NewReader(cooling), "trawl_replicas_in_cooldown"); err != nil {
			t.Error(err)
		}

		// Once there is room again, every search succeeds at once.
		a.SetSearch(shardtest.Answer(answer()))
		b.SetSearch(shardtest.Answer(answer()))
		for range 20 {
			if got, err := c.Search(t.Context(), foo); err != nil || got.Incomplete() {
				t.Fatalf("got %v, %v after the overload", got, err)
			}
		}
	})
}

func TestBusyReplicasGetNoRetriesWithoutABudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		busy := shardtest.Fail(codes.ResourceExhausted, "too many searches")
		a, b := network.Start("a:1", nil, busy), network.Start("b:1", nil, busy)
		c := connect(t, network, "a:1,b:1", noBackups)
		for range 50 {
			if _, err := c.Search(t.Context(), foo); !errors.Is(err, cluster.ErrBusy) {
				t.Fatalf("got error %v, want ErrBusy", err)
			}
		}
		if n := a.Calls() + b.Calls(); n != 50 {
			t.Errorf("%d requests for 50 searches", n)
		}
	})
}

func TestOneBusyShardLeavesAReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(answer(file("r", "a", 1))))
		network.Start("b:1", nil, shardtest.Fail(codes.ResourceExhausted, "too many searches"))
		got, err := connect(t, network, "a:1;b:1").Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 1 || len(got.Problems) != 1 || got.Problems[0].Shard != 1 ||
			!errors.Is(got.Problems[0].Err, cluster.ErrBusy) {
			t.Errorf("got %v, want one file and shard 1 too busy", got)
		}
	})
}

func TestCoolingReplicaIsTheLastResort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		only := network.Start("a:1", nil, shardtest.Fail(codes.Internal, "broken"))
		c := connect(t, network, "a:1", func(cfg *cluster.Config) { cfg.Cooldown = time.Hour })
		for range 10 {
			if _, err := c.Search(t.Context(), foo); err == nil {
				t.Fatal("search succeeded on a broken shard")
			}
		}
		only.SetSearch(shardtest.Answer(answer()))
		if _, err := c.Search(t.Context(), foo); err != nil {
			t.Errorf("the only replica was not tried during its cooldown: %v", err)
		}
	})
}

func TestOneShardDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(answer(file("r", "a", 1))))
		network.Start("b:1", nil, shardtest.Fail(codes.Internal, "disk on fire"))
		got, err := connect(t, network, "a:1;b:1,nobody:1").Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Incomplete() || len(got.Files) != 1 {
			t.Fatalf("got %v, want one file, marked incomplete", got)
		}
		if len(got.Problems) != 1 || got.Problems[0].Shard != 1 {
			t.Fatalf("problems: got %v, want one, for shard 1", got.Problems)
		}
		for _, want := range []string{"b:1", "disk on fire", "nobody:1", "refused"} {
			if !strings.Contains(got.Problems[0].Err.Error(), want) {
				t.Errorf("problem %q does not mention %q", got.Problems[0].Err, want)
			}
		}
	})
}

func TestEveryShardDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, shardtest.NewNetwork(t), "a:1,b:1;c:1")
		got, err := c.Search(t.Context(), foo)
		var unavailable *cluster.UnavailableError
		if !errors.As(err, &unavailable) {
			t.Fatalf("got %v, %v; want an UnavailableError", got, err)
		}
		if len(unavailable.Problems) != 2 {
			t.Errorf("problems: got %v, want one per shard", unavailable.Problems)
		}
	})
}

func TestInvalidQueryIsNotRetriedOrHeldAgainstReplicas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		invalid := shardtest.Fail(codes.InvalidArgument, "missing closing )")
		a, b := network.Start("a:1", nil, invalid), network.Start("b:1", nil, invalid)
		registry := prometheus.NewRegistry()
		c := connect(t, network, "a:1,b:1", func(cfg *cluster.Config) { cfg.Metrics = registry })

		const searches = 20
		for range searches {
			_, err := c.Search(t.Context(), &trawlv1.SearchRequest{Pattern: "("})
			var query *cluster.InvalidQueryError
			if !errors.As(err, &query) {
				t.Fatalf("got %v, want an InvalidQueryError", err)
			}
			if query.Reason != "missing closing )" {
				t.Errorf("reason: got %q", query.Reason)
			}
		}
		if n := a.Calls() + b.Calls(); n != searches {
			t.Errorf("%d requests for %d searches: an invalid query was retried", n, searches)
		}
		if n := gauge(t, registry, "trawl_replicas_in_cooldown"); n != 0 {
			t.Errorf("%v replicas in cooldown because of invalid queries", n)
		}
	})
}

func TestInvalidQueryDoesNotWaitForOtherShards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Hang)
		network.Start("b:1", nil, shardtest.Fail(codes.InvalidArgument, "bad"))
		start := time.Now()
		_, err := connect(t, network, "a:1;b:1").Search(t.Context(), foo)
		var query *cluster.InvalidQueryError
		if !errors.As(err, &query) {
			t.Fatalf("got %v, want an InvalidQueryError", err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Errorf("waited %v for a shard whose answer could not matter", elapsed)
		}
	})
}

func TestUnsendableQueriesNeverReachAShard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		shard := network.Start("a:1", nil, shardtest.Answer(answer()))
		c := connect(t, network, "a:1")
		for name, req := range map[string]*trawlv1.SearchRequest{
			"empty pattern":         {},
			"pattern not UTF-8":     {Pattern: "\xff"},
			"repo filter not UTF-8": {Pattern: "a", RepoFilter: "\xff"},
			"path filter not UTF-8": {Pattern: "a", PathFilter: "\xff"},
		} {
			_, err := c.Search(t.Context(), req)
			var query *cluster.InvalidQueryError
			if !errors.As(err, &query) {
				t.Errorf("%s: got %v, want an InvalidQueryError", name, err)
			}
		}
		if n := shard.Calls(); n != 0 {
			t.Errorf("the shard saw %d requests", n)
		}
	})
}

func TestCancelReachesTheShards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running atomic.Int32
		hang := func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			running.Add(1)
			defer running.Add(-1)
			return shardtest.Hang(ctx, req)
		}
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, hang)
		network.Start("b:1", nil, hang)
		c := connect(t, network, "a:1;b:1")

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() {
			_, err := c.Search(ctx, foo)
			done <- err
		}()
		synctest.Wait()
		if n := running.Load(); n != 2 {
			t.Fatalf("%d shards searching, want 2", n)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want context.Canceled", err)
		}
		synctest.Wait()
		if n := running.Load(); n != 0 {
			t.Errorf("%d shards still searching after the caller left", n)
		}
	})
}

func TestDeadlineGivesAPartialAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var budget atomic.Uint32
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, func(_ context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			budget.Store(req.TimeBudgetMs)
			return answer(file("r", "a", 1)), nil
		})
		network.Start("b:1", nil, func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			resp := answer(file("r", "b", 1))
			resp.Incomplete = true
			return shardtest.Delay(time.Duration(req.TimeBudgetMs)*time.Millisecond, shardtest.Answer(resp))(ctx, req)
		})
		network.Start("c:1", nil, shardtest.Hang)
		c := connect(t, network, "a:1;b:1;c:1")

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		got, err := c.Search(ctx, foo)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("took %v, want the caller's 2s", elapsed)
		}
		if ms := budget.Load(); ms < 1500 || ms >= 2000 {
			t.Errorf("shards were given %dms of the caller's 2s", ms)
		}
		if names(got.Files) != "r/a r/b" {
			t.Errorf("files: got %q, want those of the shards that answered", names(got.Files))
		}
		if len(got.Problems) != 2 {
			t.Fatalf("problems: got %v, want two", got.Problems)
		}
		if p := got.Problems[0]; p.Shard != 1 || !errors.Is(p.Err, cluster.ErrPartial) {
			t.Errorf("shard 1: got %v, want ErrPartial", p)
		}
		if p := got.Problems[1]; p.Shard != 2 || !errors.Is(p.Err, context.DeadlineExceeded) {
			t.Errorf("shard 2: got %v, want a timeout", p)
		}
	})
}

func TestDeadlineWithNoAnswerAtAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Hang)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := connect(t, network, "a:1").Search(ctx, foo)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want a deadline error", err)
		}
	})
}

func TestTimeBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		timeout  time.Duration // 0 for none
		asked    uint32
		min, max uint32
	}{
		{"no deadline, no limit", 0, 0, 0, 0},
		{"caller's own limit is kept", 0, 70, 70, 70},
		{"shorter limit wins", time.Second, 70, 70, 70},
		{"deadline wins", time.Second, 5000, 900, 999},
		{"short deadline", 50 * time.Millisecond, 0, 40, 49},
		{"never zero, which would mean no limit", 900 * time.Microsecond, 0, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var got uint32
				network := shardtest.NewNetwork(t)
				network.Start("a:1", nil, func(_ context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
					got = req.TimeBudgetMs
					return answer(), nil
				})
				ctx := t.Context()
				if tc.timeout > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.timeout)
					defer cancel()
				}
				req := &trawlv1.SearchRequest{Pattern: "foo", TimeBudgetMs: tc.asked}
				if _, err := connect(t, network, "a:1").Search(ctx, req); err != nil {
					t.Fatal(err)
				}
				if got < tc.min || got > tc.max {
					t.Errorf("budget %dms, want %d to %d", got, tc.min, tc.max)
				}
				if req.TimeBudgetMs != tc.asked {
					t.Error("the caller's request was changed")
				}
			})
		})
	}
}

// A user who asks for a tiny timeout must not be able to push good replicas
// into cooldown, while a replica that never answers must still end up there.
func TestTimeoutsCountOnlyAfterAFairChance(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		cooling float64
	}{
		{10 * time.Millisecond, 0},
		{5 * time.Second, 1},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := shardtest.NewNetwork(t)
				network.Start("a:1", nil, shardtest.Hang)
				registry := prometheus.NewRegistry()
				c := connect(t, network, "a:1", func(cfg *cluster.Config) { cfg.Metrics = registry })
				for range 5 {
					ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
					if _, err := c.Search(ctx, foo); err == nil {
						t.Error("search on a hanging shard succeeded")
					}
					cancel()
				}
				if n := gauge(t, registry, "trawl_replicas_in_cooldown"); n != tc.cooling {
					t.Errorf("%v replicas in cooldown, want %v", n, tc.cooling)
				}
			})
		})
	}
}

// synctest fails a test whose bubble still has goroutines when it ends, so
// this fails if any path below leaves one behind.
func TestCloseLeavesNothingRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Hang)
		network.Start("b:1", nil, shardtest.Answer(answer()))
		network.Start("c:1", nil, shardtest.Fail(codes.Internal, "broken"))
		c := connect(t, network, "a:1,b:1,c:1;nobody:1,b2:1;a2:1", backupAfter(time.Millisecond, 1))
		for range 20 {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			_, _ = c.Search(ctx, foo)
			cancel()
		}
	})
}

func TestCloseEndsRunningSearches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Hang)
		cfg := cluster.DefaultConfig(cluster.Topology{{"a:1"}})
		cfg.Dial = network.Dial
		c, err := cluster.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error)
		go func() {
			_, err := c.Search(t.Context(), foo)
			done <- err
		}()
		synctest.Wait()
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-done; err == nil {
			t.Error("a search outlived its cluster and succeeded")
		}
	})
}

func TestReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		ok := shardtest.Answer(answer())
		info := &trawlv1.InfoResponse{Generation: "g1"}
		a := network.Start("a:1", info, ok)
		b := network.Start("b:1", info, ok)
		network.Start("c:1", info, ok)
		c := connect(t, network, "a:1,b:1;c:1")

		if err := c.Ready(t.Context()); err != nil {
			t.Errorf("everything is serving: %v", err)
		}
		a.Stop()
		time.Sleep(2 * time.Second) // until every replica has been asked again
		if err := c.Ready(t.Context()); err != nil {
			t.Errorf("each shard still has a replica: %v", err)
		}
		b.SetServing(false)
		time.Sleep(2 * time.Second) // until every replica has been asked again
		if err := c.Ready(t.Context()); err == nil || !strings.Contains(err.Error(), "shard 0") {
			t.Errorf("got %v, want an error about shard 0", err)
		}
	})
}

func TestInfo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		ok := shardtest.Answer(answer())
		network.Start("a:1", &trawlv1.InfoResponse{Generation: "g", Files: 1, ContentBytes: 10, IndexBytes: 100, Trigrams: 5}, ok)
		network.Start("b:1", nil, ok) // fails, so its twin has to answer
		network.Start("b2:1", &trawlv1.InfoResponse{Generation: "g", Files: 2, ContentBytes: 20, IndexBytes: 200, Trigrams: 6}, ok)
		c := connect(t, network, "a:1;b:1,b2:1")

		got, err := c.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got.Shards != 2 || got.Files != 3 || got.ContentBytes != 30 || got.IndexBytes != 300 ||
			!slices.Equal(got.Generations, []string{"g"}) || len(got.Problems) != 0 {
			t.Errorf("got %+v, want the sums over both shards", got)
		}

		c = connect(t, network, "a:1;b:1")
		got, err = c.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got.Files != 1 || len(got.Problems) != 1 || got.Problems[0].Shard != 1 {
			t.Errorf("got %+v, want shard 0's numbers and a problem for shard 1", got)
		}
	})
}

func TestNewRejectsBadConfig(t *testing.T) {
	good := cluster.Topology{{"a:1"}}
	for name, change := range map[string]func(*cluster.Config){
		"no shards":           func(c *cluster.Config) { c.Shards = nil },
		"bad address":         func(c *cluster.Config) { c.Shards = cluster.Topology{{"a"}} },
		"negative budget":     func(c *cluster.Config) { c.Backup.Budget = -0.1 },
		"budget over 1":       func(c *cluster.Config) { c.Backup.Budget = 1.1 },
		"percentile 0":        func(c *cluster.Config) { c.Backup.Percentile = 0 },
		"percentile 95":       func(c *cluster.Config) { c.Backup.Percentile = 95 },
		"no backup delay":     func(c *cluster.Config) { c.Backup.MinDelay = 0 },
		"delays swapped":      func(c *cluster.Config) { c.Backup.MinDelay, c.Backup.MaxDelay = 2, 1 },
		"no failures allowed": func(c *cluster.Config) { c.CooldownAfter = 0 },
		"negative cooldown":   func(c *cluster.Config) { c.Cooldown = -1 },
	} {
		cfg := cluster.DefaultConfig(good)
		change(&cfg)
		if c, err := cluster.New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
			c.Close()
		}
	}
}

// Many searches at once against replicas that fail, stall and restart at
// random: with one good replica per shard every answer must be complete and
// correct. Mostly a target for the race detector.
func TestConcurrentSearchesWithFlakyReplicas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		flaky := func(resp *trawlv1.SearchResponse) shardtest.SearchFunc {
			return func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
				switch rand.IntN(4) {
				case 0:
					return nil, status.Error(codes.Unavailable, "flaky")
				case 1:
					return shardtest.Hang(ctx, req)
				default:
					return resp, nil
				}
			}
		}
		for shard := range 3 {
			resp := answer(file("r", fmt.Sprint(shard), 1))
			network.Start(fmt.Sprintf("flaky%d:1", shard), nil, flaky(resp))
			network.Start(fmt.Sprintf("good%d:1", shard), nil, shardtest.Delay(3*time.Millisecond, shardtest.Answer(resp)))
		}
		c := connect(t, network, "flaky0:1,good0:1;flaky1:1,good1:1;flaky2:1,good2:1", backupAfter(5*time.Millisecond, 1))

		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				for range 20 {
					got, err := c.Search(t.Context(), foo)
					if err != nil {
						t.Errorf("search: %v", err)
						return
					}
					if got.Incomplete() || names(got.Files) != "r/0 r/1 r/2" {
						t.Errorf("got %q, problems %v", names(got.Files), got.Problems)
					}
				}
			})
		}
		wg.Wait()
	})
}

// gauge returns the sum of a metric's values over all its label sets.
func gauge(t *testing.T, g prometheus.Gatherer, name string) float64 {
	t.Helper()
	families, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		var sum float64
		for _, m := range f.GetMetric() {
			sum += m.GetGauge().GetValue()
		}
		return sum
	}
	t.Fatalf("no metric called %s", name)
	return 0
}
