package cluster_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster/shardtest"
)

// If a line moves from a file in one shard to a file in another, the old index
// of one and the new index of the other have it twice or not at all.
func TestMixtureOfGenerationsIsMarked(t *testing.T) {
	for _, tc := range []struct {
		generations []string // by shard
		differ      []int    // the shards that must be reported
	}{
		{[]string{"old", "old", "old"}, nil},
		{[]string{"new", "old", "old"}, []int{0}},
		{[]string{"new", "old", "new"}, []int{1}},
		{[]string{"old", "new"}, []int{0}}, // a tie: the first by name counts as right
		{[]string{"old", ""}, []int{0}},    // no name is a name like any other
		{[]string{"a", "b", "c"}, []int{1, 2}},
	} {
		t.Run(fmt.Sprintf("%q", tc.generations), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := shardtest.NewNetwork(t)
				var shards string
				for i, generation := range tc.generations {
					resp := answer(file("r", fmt.Sprint(i), 1))
					resp.Generation = generation
					addr := fmt.Sprintf("s%d:1", i)
					network.Start(addr, nil, shardtest.Answer(resp))
					shards += addr + ";"
				}
				got, err := connect(t, network, shards[:len(shards)-1]).Search(t.Context(), foo)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Files) != len(tc.generations) {
					t.Errorf("got %d files, want what every shard found", len(got.Files))
				}
				var differ []int
				for _, p := range got.Problems {
					if !errors.Is(p.Err, cluster.ErrMixedGenerations) {
						t.Errorf("unexpected problem: %v", p)
					}
					differ = append(differ, p.Shard)
				}
				if !slices.Equal(differ, tc.differ) || got.Incomplete() != (len(tc.differ) > 0) {
					t.Errorf("shards %v reported, incomplete %v; want %v", differ, got.Incomplete(), tc.differ)
				}
				want := slices.Compact(slices.Sorted(slices.Values(tc.generations)))
				if !slices.Equal(got.Generations, want) {
					t.Errorf("generations: got %v, want %v", got.Generations, want)
				}
			})
		})
	}
}

// Generations of an index with two shards. From each to the next a line moves to
// a file in the other shard, so each has it once, and a mixture twice or never.
const g1, g2, g3 = "g1", "g2", "g3"

// serve returns what a shard with the generation says and finds.
func serve(generation string, shard int) (*trawlv1.InfoResponse, shardtest.SearchFunc) {
	resp := answer()
	if holder := map[string]int{g1: 1, g2: 0, g3: 1}[generation]; holder == shard {
		resp = answer(file("r", generation, 1))
	}
	resp.Generation = generation
	return &trawlv1.InfoResponse{Generation: generation, Files: 1}, shardtest.Delay(time.Millisecond, shardtest.Answer(resp))
}

// updatable is a cluster of two shards with two replicas each.
type updatable struct {
	*cluster.Cluster
	network  *shardtest.Network
	replicas [2][2]*shardtest.Shard // by shard
}

// newUpdatable starts replicas with the given generations: for each shard and
// replica the previous one, if any, and the current one.
func newUpdatable(t *testing.T, has [2][2][]string, options ...func(*cluster.Config)) *updatable {
	u := &updatable{network: shardtest.NewNetwork(t)}
	for shard := range 2 {
		for i := range 2 {
			u.start(shard, i, has[shard][i]...)
		}
	}
	u.Cluster = connect(t, u.network, "s0r0:1,s0r1:1;s1r0:1,s1r1:1", options...)
	return u
}

func (u *updatable) start(shard, replica int, generations ...string) {
	info, search := serve(generations[0], shard)
	u.replicas[shard][replica] = u.network.Start(fmt.Sprintf("s%dr%d:1", shard, replica), info, search)
	for _, g := range generations[1:] {
		u.replicas[shard][replica].SetIndex(serve(g, shard))
	}
}

// find searches, and fails the test unless the answer is complete and right for
// the one generation that it returns.
func (u *updatable) find(t *testing.T) string {
	t.Helper()
	got, err := u.Search(t.Context(), foo)
	switch {
	case err != nil:
		t.Errorf("search: %v", err)
	case got.Incomplete() || len(got.Generations) != 1:
		t.Errorf("got an answer from %v with problems %v, want a complete one", got.Generations, got.Problems)
	case names(got.Files) != "r/"+got.Generations[0]:
		t.Errorf("%s: got files %q", got.Generations[0], names(got.Files))
	default:
		return got.Generations[0]
	}
	return ""
}

func TestUpdatesGoUnnoticed(t *testing.T) {
	reload := func(u *updatable, shard, replica int, _, next string) {
		u.replicas[shard][replica].SetIndex(serve(next, shard))
	}
	restart := func(u *updatable, shard, replica int, before, next string) {
		u.replicas[shard][replica].Stop()
		time.Sleep(2 * time.Second)
		u.start(shard, replica, before, next)
		time.Sleep(5 * time.Second) // until it is connected again
	}
	type place struct{ shard, replica int }
	byShard := []place{{0, 0}, {0, 1}, {1, 0}, {1, 1}}
	byReplica := []place{{0, 0}, {1, 0}, {0, 1}, {1, 1}}
	random := slices.Clone(byShard)
	rand.Shuffle(len(random), func(i, j int) { random[i], random[j] = random[j], random[i] })
	for _, tc := range []struct {
		name   string
		update func(u *updatable, shard, replica int, before, next string)
		order  []place
	}{
		{"new file, shard by shard", reload, byShard},
		{"new file, one replica of each shard first", reload, byReplica},
		{"restart, shard by shard", restart, byShard},
		{"restart, one replica of each shard first", restart, byReplica},
		{fmt.Sprintf("restart, in the order %v", random), restart, random},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := newUpdatable(t, [2][2][]string{{{g1}, {g1}}, {{g1}, {g1}}})
				ctx, stop := context.WithCancel(t.Context())
				var clients sync.WaitGroup
				for range 4 {
					clients.Go(func() {
						for ctx.Err() == nil {
							u.find(t)
							time.Sleep(20 * time.Millisecond)
						}
					})
				}
				before := g1
				for _, next := range []string{g2, g3, g2, g1} { // the last two go back
					for _, p := range tc.order {
						tc.update(u, p.shard, p.replica, before, next)
						time.Sleep(rand.N(2 * time.Second))
					}
					time.Sleep(3 * time.Second)
					if got := u.find(t); got != next {
						t.Errorf("answers are from %q 3 s after an update to %s", got, next)
					}
					before = next
				}
				stop()
				clients.Wait()
			})
		})
	}
}

// Nothing is known yet at the first search, but shards that answer from what
// they call current would give a mixture.
func TestServerStartsDuringAnUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, [2][2][]string{{{g1, g2}, {g1, g2}}, {{g1}, {g1}}})
		var searches sync.WaitGroup
		for range 20 {
			searches.Go(func() {
				if got := u.find(t); got != "" && got != g1 {
					t.Errorf("got an answer from %s, which is not on every shard", got)
				}
			})
		}
		searches.Wait()
		for _, r := range u.replicas {
			if n := r[0].Calls() + r[1].Calls(); n != 20 {
				t.Errorf("a shard got %d requests for 20 searches", n)
			}
		}
	})
}

// The new generation is in use, and in shard 0 a single replica has it.
var almostUpdated = [2][2][]string{{{g1}, {g1, g2}}, {{g1, g2}, {g1, g2}}}

func TestOnlyReplicaWithTheGenerationDies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, almostUpdated)
		if got := u.find(t); got != g2 {
			t.Fatalf("got an answer from %q, want %s", got, g2)
		}
		u.replicas[0][1].Stop()
		for range 100 {
			if got := u.find(t); got != "" && got != g1 {
				t.Fatalf("got an answer from %s, want %s, which every shard still has", got, g1)
			}
		}
	})
}

func TestReplicasThatLackTheGenerationAreNotAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, almostUpdated, backupAfter(5*time.Millisecond, 1))
		_, search := serve(g2, 0)
		u.replicas[0][1].SetSearch(shardtest.Delay(50*time.Millisecond, search)) // slow enough for a backup
		for range 20 {
			u.find(t)
		}
		u.replicas[0][1].SetSearch(shardtest.Fail(codes.ResourceExhausted, "too many searches"))
		got, err := u.Search(t.Context(), foo)
		if err != nil || len(got.Problems) != 1 || !errors.Is(got.Problems[0].Err, cluster.ErrBusy) {
			t.Errorf("got %v, %v; want shard 0 too busy", got, err)
		}
		if n := u.replicas[0][0].Calls(); n != 0 {
			t.Errorf("a replica without the generation got %d requests", n)
		}
	})
}

// Two updates at once, before the cluster has asked again: no replica has what it
// is asked for.
func TestGenerationIsGoneFromAllReplicas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, [2][2][]string{{{g1}, {g1}}, {{g1}, {g1}}})
		u.find(t)
		for shard, replicas := range u.replicas {
			for _, r := range replicas {
				r.SetIndex(serve(g2, shard))
				r.SetIndex(serve(g3, shard))
			}
		}
		for range 20 {
			if got := u.find(t); got != "" && got != g3 {
				t.Fatalf("got an answer from %s, want %s", got, g3)
			}
		}
	})
}

// Shard 0 no longer has the generation in use, and says so when it is asked. Only
// the one after that is still on both shards.
func TestGenerationInCommonIsFoundWhileSearching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, [2][2][]string{{{g1}, {g1}}, {{g1}, {g1, g2}}})
		if got := u.find(t); got != g1 {
			t.Fatalf("got an answer from %q, want %s", got, g1)
		}
		for _, r := range u.replicas[0] {
			r.SetIndex(serve(g2, 0))
			r.SetIndex(serve(g3, 0))
		}
		for range 20 {
			if got := u.find(t); got != "" && got != g2 {
				t.Fatalf("got an answer from %s, want %s", got, g2)
			}
		}
	})
}

func TestNoGenerationInCommon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, [2][2][]string{{{g1}, {g1}}, {{g2, g3}, {g2, g3}}})
		got, err := u.Search(t.Context(), foo)
		if err != nil || len(got.Problems) != 1 || !errors.Is(got.Problems[0].Err, cluster.ErrMixedGenerations) {
			t.Errorf("got %v, %v; want an answer that is marked as a mixture", got, err)
		}
		if err := u.Ready(t.Context()); err == nil || !strings.Contains(err.Error(), "no generation") {
			t.Errorf("Ready: got %v although no answer can be complete", err)
		}
		u.replicas[0][0].SetIndex(serve(g2, 0))
		time.Sleep(2 * time.Second) // until the cluster has asked again
		for range 20 {
			if got := u.find(t); got != "" && got != g2 {
				t.Fatalf("got an answer from %s, want %s, the only one on both shards", got, g2)
			}
		}
		if err := u.Ready(t.Context()); err != nil {
			t.Errorf("Ready: %v", err)
		}
	})
}

// Shard 2 is down, and during the search the other two get a new index. Asking
// them again, for that one, fails for shard 0. The answers from before still
// belong together, so none of them may be replaced.
func TestAskingAgainDoesNotMixGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		slow := func(shard int) (*trawlv1.InfoResponse, shardtest.SearchFunc) {
			info, search := serve(g1, shard)
			return info, shardtest.Delay(1500*time.Millisecond, search) // long enough for the cluster to ask what they have
		}
		var shards [3]*shardtest.Shard
		for i := range shards {
			info, search := slow(i)
			if i == 2 {
				search = shardtest.Delay(1500*time.Millisecond, shardtest.Fail(codes.Unavailable, "down"))
			}
			shards[i] = network.Start(fmt.Sprintf("s%d:1", i), info, search)
		}
		c := connect(t, network, "s0:1;s1:1;s2:1")
		if _, err := c.Search(t.Context(), foo); err != nil { // so that g1 is in use
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second) // until shard 2 is asked again

		info, _ := serve(g2, 0)
		shards[0].SetIndex(info, shardtest.Fail(codes.Unavailable, "down as well"))
		shards[1].SetIndex(serve(g2, 1))
		got, err := c.Search(t.Context(), foo)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Generations, []string{g1}) {
			t.Errorf("got an answer from %v, want one from %s alone", got.Generations, g1)
		}
		if len(got.Problems) != 1 || got.Problems[0].Shard != 2 {
			t.Errorf("got problems %v, want shard 2 alone", got.Problems)
		}
		if n := shards[0].Calls(); n != 3 {
			t.Errorf("shard 0 got %d requests, want 3: this test is about asking again", n)
		}
	})
}

// Every visitor of the page asks for this, so it must not cost the shards anything.
func TestInfoAndReadyAskNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdatable(t, almostUpdated)
		check := func(works bool) {
			t.Helper()
			info, err := u.Info(t.Context())
			if works != (err == nil) || works && (info.Files != 2 || !slices.Equal(info.Generations, []string{g2})) {
				t.Errorf("Info: got %+v, %v", info, err)
			}
			if err := u.Ready(t.Context()); works != (err == nil) {
				t.Errorf("Ready: got %v", err)
			}
		}
		check(true)
		for _, r := range u.replicas {
			r[0].Stop()
			r[1].Stop()
		}
		check(true) // nobody has been asked since
		time.Sleep(2 * time.Second)
		check(false)
	})
}

// Without an interval, a server that nobody uses leaves the processor alone.
func TestWatchInterval(t *testing.T) {
	for _, tc := range []struct {
		interval time.Duration
		want     int // looks in a minute
	}{{0, 1}, {time.Second, 60}, {20 * time.Second, 3}} {
		synctest.Test(t, func(t *testing.T) {
			network := shardtest.NewNetwork(t)
			shard := network.Start("s0:1", nil, shardtest.Answer(answer()))
			connect(t, network, "s0:1", func(cfg *cluster.Config) { cfg.WatchInterval = tc.interval })
			time.Sleep(time.Minute - time.Millisecond)
			if got := shard.Looks(); got != tc.want {
				t.Errorf("interval %v: got %d looks in a minute, want %d", tc.interval, got, tc.want)
			}
		})
	}
}
