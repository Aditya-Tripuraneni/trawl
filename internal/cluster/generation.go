package cluster

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// All shards of a search should answer from the same generation of the index. If
// a line has moved to a file in another shard, the old index of one shard and
// the new one of another have it twice or not at all.
//
// A shard server can search its current generation and the one before. So while
// servers change over one after another, the old generation stays on every shard
// until the new one is on every shard as well.

// lookTimeout is how long a replica may take to say what it has.
const lookTimeout = time.Second

// choice is a generation of the index, or the zero value if none is known.
type choice struct {
	generation string
	known      bool
}

// watch asks all replicas what they have, and again after each interval until ctx
// ends. If the interval is 0, it asks only once.
func (c *Cluster) watch(ctx context.Context, interval time.Duration) {
	var first sync.WaitGroup
	for _, s := range c.shards {
		for i := range s.replicas {
			first.Add(1)
			c.watchers.Go(func() {
				s.look(ctx, i)
				first.Done()
				for interval > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(interval):
						s.look(ctx, i)
					}
				}
			})
		}
	}
	c.watchers.Go(func() {
		first.Wait()
		close(c.looked)
	})
}

// waitForFirstLook returns once every replica has been asked, or ctx has ended.
// Without it, a server that starts during an update would mix generations.
func (c *Cluster) waitForFirstLook(ctx context.Context) {
	select {
	case <-c.looked:
	case <-ctx.Done():
	}
}

// look asks a replica what it has, and keeps the answer. This says little about
// searches, so the balancer does not hear of it.
func (s *shard) look(caller context.Context, i int) {
	ctx, cancel := context.WithTimeout(caller, lookTimeout)
	defer cancel()
	r := s.replicas[i]
	err := r.serving(ctx)
	if err == nil {
		var info *trawlv1.InfoResponse
		if info, err = r.shard.Info(ctx, &trawlv1.InfoRequest{}); err == nil {
			err = s.checkIdentity(info)
		}
		if err == nil {
			r.state.Store(&state{info: info})
			return
		}
		err = fmt.Errorf("%s: %w", r.addr, err)
	}
	if caller.Err() == nil { // else the replica may not be to blame
		r.state.Store(&state{err: err})
	}
}

// searchable returns the generations that a replica can search.
func searchable(info *trawlv1.InfoResponse) []string {
	if len(info.Generations) == 0 { // from before shards could have two
		return []string{info.Generation}
	}
	return info.Generations
}

// lacking marks the replicas that are known not to have a generation.
func (s *shard) lacking(want choice) []bool {
	lacking := make([]bool, len(s.replicas))
	for i, r := range s.replicas {
		info := r.info()
		lacking[i] = want.known && info != nil && !slices.Contains(searchable(info), want.generation)
	}
	return lacking
}

// has reports whether a replica that can be used is known to have a generation.
func (s *shard) has(want choice) bool {
	for i, r := range s.replicas {
		if info := r.info(); info != nil && slices.Contains(searchable(info), want.generation) && s.balancer.available(i) {
			return want.known
		}
	}
	return false
}

// choose returns the generation to search, and whether every shard has it. It is
// the one that most shards have; among equals the one that most replicas name as
// their current one; and among those the one in use. So searches move to a new
// index once it is on every shard and on most replicas. Going back to an older
// index is no different, which is why it does not matter which one is newer.
//
// If nothing is known, it stays with the one in use.
func (c *Cluster) choose() (best choice, complete bool) {
	shards := make(map[string]int)  // that have the generation
	current := make(map[string]int) // replicas that name it as their current one
	for _, s := range c.shards {
		var here []string
		for i, r := range s.replicas {
			if info := r.info(); info != nil && s.balancer.available(i) {
				current[info.Generation]++
				here = append(here, searchable(info)...)
			}
		}
		for _, g := range distinct(here) {
			shards[g]++
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	best = c.inUse
	for _, g := range slices.Sorted(maps.Keys(shards)) {
		if !best.known || cmp.Or(
			cmp.Compare(shards[g], shards[best.generation]),
			cmp.Compare(current[g], current[best.generation])) > 0 {
			best = choice{g, true}
		}
	}
	if best != c.inUse && c.inUse.known {
		c.log.Info("searching another generation of the index", "generation", best.generation, "before", c.inUse.generation)
	}
	c.inUse = best
	return best, shards[best.generation] == len(c.shards)
}

// searchOneGeneration asks all shards for answers from the same generation.
//
// What is known about the replicas can be out of date by a moment. If an answer
// does not fit, the choice is made again, with what has been learnt from asking,
// and shards that can do better are asked again, once. What they say then counts
// only if more shards agree than before: if some cannot be reached any more, the
// first answers may belong together better.
func (c *Cluster) searchOneGeneration(ctx context.Context, ask func(*shard, choice) answer[*trawlv1.SearchResponse]) []answer[*trawlv1.SearchResponse] {
	c.waitForFirstLook(ctx)
	answers := make([]answer[*trawlv1.SearchResponse], len(c.shards))
	want, _ := c.choose()
	fits := func(a answer[*trawlv1.SearchResponse]) bool {
		return a.err == nil && a.resp.Generation == want.generation
	}
	c.eachShard(func(i int, s *shard) { answers[i] = ask(s, want) })
	if !slices.ContainsFunc(answers, func(a answer[*trawlv1.SearchResponse]) bool { return !fits(a) }) {
		return answers
	}

	before := want
	want, _ = c.choose()
	better := slices.Clone(answers)
	c.eachShard(func(i int, s *shard) {
		// A shard that failed would do so again, unless it is for another generation.
		if fits(answers[i]) || !s.has(want) || (answers[i].err != nil && want == before) {
			return
		}
		if again := ask(s, want); fits(again) {
			better[i] = again
		}
	})
	if agreeing(better) > agreeing(answers) {
		return better
	}
	return answers
}

// agreeing returns how many shards answered from the generation that most did.
func agreeing(answers []answer[*trawlv1.SearchResponse]) int {
	generation := commonest(answers)
	n := 0
	for _, a := range answers {
		if a.err == nil && a.resp.Generation == generation {
			n++
		}
	}
	return n
}

// Info describes the index that the cluster serves.
type Info struct {
	Shards int
	// The sums over the shards that answered.
	Files        uint64
	ContentBytes uint64
	IndexBytes   uint64
	Generations  []string  // the distinct ones, sorted; several while the index is replaced
	Problems     []Problem // shards of which nothing is known
}

// Info adds up the index sizes of all shards. It asks nobody, but uses what the
// replicas said when they were last asked. It fails only if nothing is known
// about any shard.
func (c *Cluster) Info(ctx context.Context) (*Info, error) {
	c.waitForFirstLook(ctx)
	want, _ := c.choose()
	info := &Info{Shards: len(c.shards)}
	for i, s := range c.shards {
		var found *trawlv1.InfoResponse
		for _, r := range s.replicas {
			if have := r.info(); have != nil && (found == nil || have.Generation == want.generation) {
				found = have
			}
		}
		if found == nil {
			info.Problems = append(info.Problems, Problem{i, s.ready()})
			continue
		}
		info.Files += found.Files
		info.ContentBytes += found.ContentBytes
		info.IndexBytes += found.IndexBytes
		info.Generations = append(info.Generations, found.Generation)
	}
	if len(info.Problems) == len(c.shards) {
		return nil, &UnavailableError{Problems: info.Problems}
	}
	info.Generations = distinct(info.Generations)
	return info, nil
}

// Ready returns nil if a search would get a complete answer, as far as is known
// from when the replicas were last asked: every shard has a replica that is
// serving, and there is a generation of the index that all shards have.
func (c *Cluster) Ready(ctx context.Context) error {
	c.waitForFirstLook(ctx)
	var errs []error
	for _, s := range c.shards {
		if err := s.ready(); err != nil {
			errs = append(errs, fmt.Errorf("shard %d: %w", s.index, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if _, complete := c.choose(); !complete {
		return errors.New("no generation of the index is on every shard")
	}
	return nil
}

// ready returns nil if a replica was serving when it was last asked, and
// otherwise why none was.
func (s *shard) ready() error {
	var errs []error
	for _, r := range s.replicas {
		switch st := r.state.Load(); {
		case st == nil:
			errs = append(errs, fmt.Errorf("%s: %w", r.addr, context.DeadlineExceeded))
		case st.err == nil:
			return nil
		default:
			errs = append(errs, st.err)
		}
	}
	return errors.Join(errs...)
}
