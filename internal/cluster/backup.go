package cluster

import (
	"math"
	"slices"
	"sync"
	"time"
)

const (
	// delayWindow is how many recent searches the backup delay is based on.
	delayWindow = 1024
	// delayRefresh is how many searches pass between looks at the window, which
	// has to be sorted each time. Until the first look the delay is MaxDelay.
	delayRefresh = 32

	// backupBurst is how many backups may be saved up, so that a server with
	// little traffic can still afford one when it needs it.
	backupBurst = 10
	// backupsPerSecond is how many backups are allowed on top, whatever the
	// traffic. Otherwise searches that are waiting for the budget when traffic
	// stops would wait until their deadline, because only new ones add to it.
	backupsPerSecond = 2
)

// delayTracker works out how long to wait for a replica before asking another.
type delayTracker struct {
	policy BackupPolicy

	mu      sync.Mutex
	samples []time.Duration // the last delayWindow of them, in no useful order
	oldest  int             // where the next sample goes once the window is full
	sorted  []time.Duration // a copy to sort, kept to save allocating it each time
	pending int             // samples since the last refresh
	delay   time.Duration
}

func newDelayTracker(policy BackupPolicy) *delayTracker {
	return &delayTracker{policy: policy, delay: policy.MaxDelay}
}

func (d *delayTracker) current() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.delay
}

func (d *delayTracker) observe(latency time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.samples) < delayWindow {
		d.samples = append(d.samples, latency)
	} else {
		d.samples[d.oldest] = latency
		d.oldest = (d.oldest + 1) % delayWindow
	}
	d.pending++
	if d.pending < delayRefresh {
		return
	}
	d.pending = 0
	d.sorted = append(d.sorted[:0], d.samples...)
	slices.Sort(d.sorted)
	rank := int(math.Ceil(d.policy.Percentile * float64(len(d.sorted))))
	d.delay = min(max(d.sorted[rank-1], d.policy.MinDelay), d.policy.MaxDelay)
}

// budget is a token bucket that each search and each second fill a little, and
// that each backup takes one token from.
type budget struct {
	perSearch float64

	mu      sync.Mutex
	tokens  float64
	updated time.Time
}

func newBudget(perSearch float64) *budget {
	return &budget{perSearch: perSearch, tokens: backupBurst, updated: time.Now()}
}

func (b *budget) earn() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.add(b.perSearch)
}

func (b *budget) add(tokens float64) {
	now := time.Now()
	tokens += now.Sub(b.updated).Seconds() * backupsPerSecond
	b.updated = now
	b.tokens = min(b.tokens+tokens, backupBurst)
}

func (b *budget) spend() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.add(0)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
