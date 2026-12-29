package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

// disruptor kills and restarts shard processes, and changes the index they
// serve, while searches are running.
type disruptor struct {
	cluster     *harness.Cluster
	index       index
	generations [2]generation

	// locks has one per replica, held while its process is being replaced.
	locks [][]sync.Mutex

	mu         sync.Mutex
	current    int // which generation
	kills      int
	swaps      int
	slowReturn time.Duration // the longest until a restarted replica was used again
}

func newDisruptor(cluster *harness.Cluster, index index, generations [2]generation) *disruptor {
	d := &disruptor{cluster: cluster, index: index, generations: generations}
	for _, replicas := range cluster.Replicas {
		d.locks = append(d.locks, make([]sync.Mutex, len(replicas)))
	}
	return d
}

func (d *disruptor) generation() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.generations[d.current].name
}

// reset starts counting anew.
func (d *disruptor) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.kills, d.swaps, d.slowReturn = 0, 0, 0
}

func (d *disruptor) String() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("%d kills, %d index swaps, restarted replicas used again within %v",
		d.kills, d.swaps, d.slowReturn.Round(time.Millisecond))
}

// killWithSpare keeps killing replicas in all shards at once, but never the
// last good one of a shard. No search may notice.
func (d *disruptor) killWithSpare(ctx context.Context) error {
	return d.forEach(len(d.cluster.Replicas), func(shard int) error {
		for ctx.Err() == nil {
			replica := rand.IntN(len(d.cluster.Replicas[shard]))
			before, err := d.killAndRestart(ctx, shard, replica)
			if err != nil {
				return err
			}
			// Healthy is not enough: the query server has to have found out
			// before the other one may go.
			if err := d.waitUsed(ctx, shard, replica, before); err != nil {
				return err
			}
			sleep(ctx, randomUpTo(time.Second))
		}
		return nil
	})
}

// killAny kills every replica now and then, whatever the others are doing, so
// that sometimes a shard has none left.
func (d *disruptor) killAny(ctx context.Context) error {
	replicas := len(d.cluster.Replicas[0])
	return d.forEach(len(d.cluster.Replicas)*replicas, func(i int) error {
		for sleep(ctx, randomUpTo(3*time.Second)) {
			if _, err := d.killAndRestart(ctx, i/replicas, i%replicas); err != nil {
				return err
			}
		}
		return nil
	})
}

// swap keeps changing between the generations: first the symlink, then a signal
// to one replica after another, as a rolling update does.
func (d *disruptor) swap(ctx context.Context) error {
	for sleep(ctx, randomUpTo(500*time.Millisecond)) {
		if err := d.swapOnce(ctx, randomUpTo(20*time.Millisecond)); err != nil {
			return err
		}
	}
	return nil
}

func (d *disruptor) swapOnce(ctx context.Context, pause time.Duration) error {
	d.mu.Lock()
	d.current = 1 - d.current
	d.swaps++
	next := d.generations[d.current]
	d.mu.Unlock()
	if err := d.index.use(next); err != nil {
		return err
	}
	for shard, replicas := range d.cluster.Replicas {
		for i, r := range replicas {
			// All of them get the signal even if the test is ending, so that
			// none is left behind with the old index.
			sleep(ctx, pause)
			d.locks[shard][i].Lock()
			err := r.Signal(syscall.SIGHUP)
			d.locks[shard][i].Unlock()
			// One that is dead right now will start with the new index.
			if err != nil && !errors.Is(err, os.ErrProcessDone) {
				return fmt.Errorf("signal shard %d: %w", shard, err)
			}
		}
	}
	return nil
}

// killAndRestart returns how many searches the replica had answered when it was
// restarted. A count from before the kill would be too low: the last answers
// would look as if the replica was being used again.
func (d *disruptor) killAndRestart(ctx context.Context, shard, replica int) (answered float64, err error) {
	d.locks[shard][replica].Lock()
	defer d.locks[shard][replica].Unlock()
	r := d.cluster.Replicas[shard][replica]
	select {
	case <-r.Exited():
		return 0, fmt.Errorf("replica %d of shard %d ended by itself", replica, shard)
	default:
	}
	r.Kill()
	d.mu.Lock()
	d.kills++
	d.mu.Unlock()
	sleep(ctx, randomUpTo(time.Second))
	answered, err = d.answered(ctx, shard, replica)
	// Also when the test is ending, so that it ends with everything running.
	if restartErr := r.Restart(context.WithoutCancel(ctx)); restartErr != nil {
		err = errors.Join(err, fmt.Errorf("restart replica %d of shard %d: %w", replica, shard, restartErr))
	}
	return answered, err
}

// waitUsed waits until the query server gets answers from a replica again.
func (d *disruptor) waitUsed(ctx context.Context, shard, replica int, before float64) error {
	start := time.Now()
	for sleep(ctx, 20*time.Millisecond) {
		now, err := d.answered(ctx, shard, replica)
		if err != nil {
			return err
		}
		if now > before {
			d.mu.Lock()
			d.slowReturn = max(d.slowReturn, time.Since(start))
			d.mu.Unlock()
			return nil
		}
		if time.Since(start) > 30*time.Second {
			return fmt.Errorf("replica %d of shard %d is healthy again but gets no searches", replica, shard)
		}
	}
	return nil
}

// answered returns how many searches a replica has answered so far.
func (d *disruptor) answered(ctx context.Context, shard, replica int) (float64, error) {
	m, err := d.cluster.ReadMetrics(ctx)
	if ctx.Err() != nil {
		return 0, nil // the test is over
	}
	if err != nil {
		return 0, err
	}
	return m.Sum("trawl_replica_search_seconds_count",
		fmt.Sprintf("shard=%q", fmt.Sprint(shard)), fmt.Sprintf("replica=%q", d.cluster.Replicas[shard][replica].Addr)), nil
}

func (d *disruptor) forEach(n int, f func(i int) error) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = f(i) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func randomUpTo(d time.Duration) time.Duration { return time.Duration(rand.Int64N(int64(d))) }
