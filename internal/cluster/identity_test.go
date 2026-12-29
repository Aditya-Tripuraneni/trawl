package cluster_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster/shardtest"
)

// All of these gave wrong totals and no error before shards said what they hold.
func TestWrongShardsNeverContribute(t *testing.T) {
	type ids = []shardtest.Identity
	of := func(shard, count uint32) shardtest.Identity { return shardtest.Identity{Shard: shard, Count: count} }
	for _, tc := range []struct {
		name  string
		holds ids   // by each of the listed shards
		wrong []int // the shards that must be reported
	}{
		{"all right", ids{of(0, 2), of(1, 2)}, nil},
		{"swapped", ids{of(1, 2), of(0, 2)}, []int{0, 1}},
		{"the same shard twice", ids{of(0, 2), of(0, 2)}, []int{1}},
		{"fewer servers than shards", ids{of(0, 3), of(1, 3)}, []int{0, 1}},
		{"one server ahead of the others", ids{of(0, 2), of(1, 3)}, []int{1}},
		{"a server that does not say", ids{of(0, 2), {}}, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := shardtest.NewNetwork(t)
				for i, addr := range []string{"a:1", "b:1"} {
					s := network.Start(addr, &trawlv1.InfoResponse{Generation: "g1", Files: 1}, shardtest.Answer(answer(file("r", addr, 1))))
					s.SetIdentity(tc.holds[i])
				}
				c := connect(t, network, "a:1;b:1")
				check := func(what string, right uint64, problems []cluster.Problem, err error) {
					t.Helper()
					if unavailable, ok := errors.AsType[*cluster.UnavailableError](err); ok && len(tc.wrong) == 2 {
						problems = unavailable.Problems
					} else if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					if want := uint64(2 - len(tc.wrong)); right != want {
						t.Errorf("%s: %d shards contributed, want %d", what, right, want)
					}
					if len(problems) != len(tc.wrong) {
						t.Fatalf("%s: got problems %v, want shards %v", what, problems, tc.wrong)
					}
					for i, p := range problems {
						if p.Shard != tc.wrong[i] || !errors.Is(p.Err, cluster.ErrWrongShard) {
							t.Errorf("%s: got problem %v, want the wrong shard at %d", what, p, tc.wrong[i])
						}
					}
				}

				result, err := c.Search(t.Context(), foo)
				if result == nil {
					result = &cluster.Result{Stats: &trawlv1.SearchStats{}}
				}
				check("Search", result.Stats.FilesMatched, result.Problems, err)

				info, err := c.Info(t.Context())
				if info == nil {
					info = &cluster.Info{}
				}
				check("Info", info.Files, info.Problems, err)

				if err := c.Ready(t.Context()); (err == nil) != (len(tc.wrong) == 0) || err != nil && !errors.Is(err, cluster.ErrWrongShard) {
					t.Errorf("Ready: got %v with wrong shards %v", err, tc.wrong)
				}
			})
		})
	}
}

func TestWrongReplicaNextToARightOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		info := &trawlv1.InfoResponse{Generation: "g1", Files: 1}
		network.Start("a:1", info, shardtest.Answer(answer(file("r", "right", 1))))
		b := network.Start("b:1", info, shardtest.Answer(answer(file("r", "b", 1))))
		b.SetIdentity(shardtest.Identity{Shard: 1, Count: 2})
		var log bytes.Buffer
		registry := prometheus.NewRegistry()
		c := connect(t, network, "a:1,b:1", noBackups, func(cfg *cluster.Config) {
			cfg.CooldownAfter = 3
			cfg.Cooldown = 10 * time.Second
			cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
			cfg.Metrics = registry
		})
		search := func() (fromB int) {
			t.Helper()
			for range 100 {
				got, err := c.Search(t.Context(), foo)
				if err != nil || got.Incomplete() || len(got.Files) != 1 {
					t.Fatalf("got %v, %v; want the one file and nothing missing", got, err)
				}
				if string(got.Files[0].Path) == "b" {
					fromB++
				}
			}
			return fromB
		}

		for range 3 { // with a trial of the wrong replica each time
			if n := search(); n != 0 {
				t.Errorf("%d answers came from the wrong shard", n)
			}
			time.Sleep(10 * time.Second)
		}
		if n := b.Calls(); n != 5 {
			t.Errorf("the wrong shard was asked %d times, want 3 and then two trials", n)
		}
		if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "b:1") ||
			!strings.Contains(log.String(), "shard 1 of 2") {
			t.Errorf("want one line about b:1 that says what it holds, got %d:\n%s", n, &log)
		}
		const errorCount = `
			# HELP trawl_replica_errors_total Failed requests to a replica by gRPC status code, or WrongShard if it answered for another part of the index.
			# TYPE trawl_replica_errors_total counter
			trawl_replica_errors_total{code="WrongShard",replica="b:1",shard="0"} 5
		`
		if err := testutil.GatherAndCompare(registry, strings.NewReader(errorCount), "trawl_replica_errors_total"); err != nil {
			t.Error(err)
		}
		if err := c.Ready(t.Context()); err != nil {
			t.Errorf("not ready, although one replica is right: %v", err)
		}

		// The right segment is all it takes to be let back in.
		b.SetIdentity(shardtest.Identity{Shard: 0, Count: 1})
		if n := search(); n < 20 {
			t.Errorf("only %d of 100 answers came from the replica after it was put right", n)
		}
	})
}

func TestOnlyReplicaIsUsedAsSoonAsItIsRight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		a := network.Start("a:1", &trawlv1.InfoResponse{Generation: "g1"}, shardtest.Answer(answer()))
		a.SetIdentity(shardtest.Identity{Shard: 2, Count: 3})
		c := connect(t, network, "a:1", func(cfg *cluster.Config) { cfg.Cooldown = time.Hour })
		for range 10 {
			if _, err := c.Search(t.Context(), foo); !errors.Is(err, cluster.ErrWrongShard) {
				t.Fatalf("got error %v, want ErrWrongShard", err)
			}
		}
		a.SetIdentity(shardtest.Identity{Shard: 0, Count: 1})
		if got, err := c.Search(t.Context(), foo); err != nil || got.Incomplete() {
			t.Errorf("got %v, %v from the right segment", got, err)
		}
		time.Sleep(2 * time.Second) // until every replica has been asked again
		if err := c.Ready(t.Context()); err != nil {
			t.Errorf("not ready with the right segment: %v", err)
		}
	})
}
