package cluster

import (
	"math/rand/v2"
	"sync"
	"time"
)

// outcome is what a finished request says about the replica that handled it.
type outcome int

const (
	succeeded outcome = iota
	failed
	// abandoned requests ended early for a reason that was not the replica's:
	// the caller left, or another replica answered first.
	abandoned
	// refused requests found no room. The replica works, and to avoid it would
	// only push its share of an overload onto the others.
	refused
)

// balancer chooses which replica of one shard gets the next request.
//
// It takes the less loaded of two replicas picked at random, which spreads load
// almost as evenly as always taking the least loaded, but without every request
// rushing to the same replica when several query servers share a cluster.
//
// A replica that keeps failing is left alone for a while. That also stops it
// from attracting traffic: failing fast makes it look idle.
type balancer struct {
	maxFailures int
	cooldown    time.Duration

	mu       sync.Mutex
	replicas []replicaLoad
}

type replicaLoad struct {
	inFlight  int
	failures  int // in a row
	coolUntil time.Time
}

func newBalancer(replicas, maxFailures int, cooldown time.Duration) *balancer {
	return &balancer{
		maxFailures: maxFailures,
		cooldown:    cooldown,
		replicas:    make([]replicaLoad, replicas),
	}
}

// acquire picks a replica that is not marked in tried and counts a request
// against it until release is called. If only replicas in cooldown are left, it
// picks one of those if lastResort is set, and otherwise returns false.
func (b *balancer) acquire(tried []bool, lastResort bool) (replica int, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	var ready, cooling []int
	for i := range b.replicas {
		switch {
		case tried[i]:
		case b.ready(i, now):
			ready = append(ready, i)
		default:
			cooling = append(cooling, i)
		}
	}
	candidates := ready
	if len(candidates) == 0 && lastResort {
		candidates = cooling
	}
	if len(candidates) == 0 {
		return 0, false
	}
	replica = b.lessLoaded(candidates)
	b.replicas[replica].inFlight++
	return replica, true
}

// ready reports whether a replica may get ordinary traffic. After a cooldown it
// gets a single request as a trial, and no more until that one has succeeded.
func (b *balancer) ready(i int, now time.Time) bool {
	r := &b.replicas[i]
	return r.failures < b.maxFailures || (r.inFlight == 0 && !now.Before(r.coolUntil))
}

func (b *balancer) lessLoaded(candidates []int) int {
	if len(candidates) == 1 {
		return candidates[0]
	}
	i := rand.IntN(len(candidates))
	j := rand.IntN(len(candidates) - 1)
	if j >= i {
		j++
	}
	first, second := candidates[i], candidates[j]
	if b.replicas[second].inFlight < b.replicas[first].inFlight {
		return second
	}
	return first
}

// release ends a request started by acquire. It reports whether the replica
// went into or came out of cooldown because of it.
func (b *balancer) release(replica int, o outcome) (entered, left bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := &b.replicas[replica]
	r.inFlight--
	wasCooling := r.failures >= b.maxFailures
	switch o {
	case succeeded:
		r.failures = 0
	case failed:
		r.failures++
	case abandoned, refused:
		return false, false
	}
	isCooling := r.failures >= b.maxFailures
	if isCooling {
		r.coolUntil = time.Now().Add(b.cooldown)
	}
	return isCooling && !wasCooling, wasCooling && !isCooling
}

// cooling returns how many replicas are in cooldown or waiting for a trial.
func (b *balancer) cooling() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for i := range b.replicas {
		if b.replicas[i].failures >= b.maxFailures {
			n++
		}
	}
	return n
}
