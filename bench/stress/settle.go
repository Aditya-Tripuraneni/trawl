package main

import (
	"context"
	"fmt"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

const (
	settleTime = 30 * time.Second
	// strayGoroutines is how many more than before may be running. gRPC and
	// the HTTP server keep a few per connection.
	strayGoroutines = 50
	// inARow is how often every query must be answered well, so that every
	// replica gets asked.
	inARow = 10
)

// settle waits until the cluster is as good as new: every query gets a right
// and complete answer from the current index alone, many times in a row, and
// the query server has no more goroutines than when it was idle. idle is 0 if
// that is not known yet.
func settle(ctx context.Context, truth *truth, d *disruptor, idle float64) error {
	start := time.Now()
	for good, i := 0, 0; good < inARow*len(queries); i++ {
		resp, err := d.cluster.Client.Search(ctx, queries[i%len(queries)].API(maxFiles, 1))
		err = perfect(truth, i%len(queries), resp, err, d.generation())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			good++
			continue
		}
		good = 0
		if time.Since(start) > settleTime {
			return fmt.Errorf("answers are still not right after %v: query %q: %w", settleTime, queries[i%len(queries)].Name, err)
		}
		sleep(ctx, 10*time.Millisecond)
	}
	if took := time.Since(start); took > time.Second {
		fmt.Printf("    all well again after %v\n", took.Round(time.Millisecond))
	}

	for idle > 0 {
		now, err := goroutines(ctx, d)
		if err != nil {
			return err
		}
		if now <= idle+strayGoroutines {
			break
		}
		if time.Since(start) > settleTime {
			return fmt.Errorf("the query server has %.0f goroutines although it is idle, but had %.0f at first", now, idle)
		}
		sleep(ctx, 100*time.Millisecond)
	}
	return ctx.Err()
}

func perfect(truth *truth, query int, resp *api.SearchResponse, err error, generation string) error {
	if o, why := classify(truth, query, resp, err); o != right {
		return fmt.Errorf("%s: %s", o, why)
	}
	if len(resp.Generations) != 1 || resp.Generations[0] != generation {
		return fmt.Errorf("answered from %v, not only from %s", resp.Generations, generation)
	}
	return nil
}

func goroutines(ctx context.Context, d *disruptor) (float64, error) {
	m, err := d.cluster.ReadMetrics(ctx)
	if err != nil {
		return 0, err
	}
	return m["go_goroutines"], nil
}
