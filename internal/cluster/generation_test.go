package cluster_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"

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
