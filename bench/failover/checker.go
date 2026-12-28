package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// totals are the counts that a complete answer must report.
type totals struct{ Files, Lines uint64 }

// checker sends searches at a fixed rate and judges every answer.
type checker struct {
	client  *api.Client
	queries []harness.Query
	want    []totals
	qps     float64

	mu      sync.Mutex
	current *observation // nil while nobody is watching
}

func newChecker(client *api.Client, queries []harness.Query, qps float64) *checker {
	return &checker{client: client, queries: queries, qps: qps}
}

func (c *checker) search(ctx context.Context, query int) (*api.SearchResponse, error) {
	body, err := c.client.SearchRaw(ctx, c.queries[query].API(5, 1))
	if err != nil {
		return nil, err
	}
	var resp api.SearchResponse
	return &resp, json.Unmarshal(body, &resp)
}

// learn asks every query once while all is well. The totals must be equal to
// truth where that is known, and are what later answers are compared with.
func (c *checker) learn(ctx context.Context, truth []totals) error {
	for i, q := range c.queries {
		resp, err := c.search(ctx, i)
		if err != nil {
			return fmt.Errorf("query %s: %w", q.Name, err)
		}
		got := totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched}
		if resp.Incomplete {
			return fmt.Errorf("query %s: incomplete although all shards are up: %+v", q.Name, resp.Problems)
		}
		if truth != nil && got != truth[i] {
			return fmt.Errorf("query %s, %q: found %+v, but a scan of the files finds %+v", q.Name, q.Pattern, got, truth[i])
		}
		c.want = append(c.want, got)
	}
	source := "taken from the healthy cluster"
	if truth != nil {
		source = "equal to a scan of all files"
	}
	fmt.Printf("%d queries, totals %s\n", len(c.queries), source)
	return nil
}

// start sends searches until the returned function is called.
func (c *checker) start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var searches sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		begin := time.Now()
		for i := 0; ; i++ {
			due := begin.Add(time.Duration(float64(i) / c.qps * float64(time.Second)))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(due)):
			}
			c.mu.Lock()
			o := c.current
			if o != nil {
				o.running.Add(1)
			}
			c.mu.Unlock()
			searches.Go(func() {
				query := i % len(c.queries)
				resp, err := c.search(ctx, query)
				if o != nil {
					o.add(c, query, resp, err)
					o.running.Done()
				}
			})
		}
	}()
	return func() {
		cancel()
		<-done
		searches.Wait()
	}
}

// watch judges the searches sent from now until d after during returns.
func (c *checker) watch(ctx context.Context, d time.Duration, want expectation, during func() error) (*observation, error) {
	o := &observation{want: want}
	c.mu.Lock()
	c.current = o
	c.mu.Unlock()

	var err error
	if during != nil {
		err = during()
	}
	if err == nil {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			err = ctx.Err()
		}
	}

	c.mu.Lock()
	c.current = nil
	c.mu.Unlock()
	o.running.Wait()
	return o, err
}

// waitComplete waits until every query gets a complete and right answer.
func (c *checker) waitComplete(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for i := 0; i < len(c.queries); {
		resp, err := c.search(ctx, i)
		if err = complete()(c.want[i], resp, err); err == nil {
			i++
			continue
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("answers are still not complete after %v: %w", timeout, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}

// expectation says what is wrong with an answer, or nil if it is as it should be.
type expectation func(want totals, resp *api.SearchResponse, err error) error

func complete() expectation {
	return func(want totals, resp *api.SearchResponse, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("failed: %w", err)
		case resp.Incomplete:
			return fmt.Errorf("incomplete: %+v", resp.Problems)
		}
		if got := (totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched}); got != want {
			return fmt.Errorf("found %+v, want %+v", got, want)
		}
		return nil
	}
}

// missing expects answers that lack one shard, and say so.
func missing(shard int) expectation {
	return func(want totals, resp *api.SearchResponse, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("failed instead of answering from the other shards: %w", err)
		case !resp.Incomplete:
			return errors.New("not marked incomplete")
		case len(resp.Problems) != 1 || resp.Problems[0].Shard != shard:
			return fmt.Errorf("blames %+v, not only shard %d", resp.Problems, shard)
		}
		if got := (totals{resp.Stats.FilesMatched, resp.Stats.LinesMatched}); got.Files > want.Files || got.Lines > want.Lines {
			return fmt.Errorf("found %+v, more than the %+v there are", got, want)
		}
		return nil
	}
}

// observation is what was seen of the searches sent in one situation.
type observation struct {
	want    expectation
	running sync.WaitGroup

	mu         sync.Mutex
	sent       int
	incomplete int
	failed     int
	bad        int
	examples   []string
}

func (o *observation) add(c *checker, query int, resp *api.SearchResponse, err error) {
	verdict := o.want(c.want[query], resp, err)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent++
	switch {
	case err != nil:
		o.failed++
	case resp.Incomplete:
		o.incomplete++
	}
	if verdict != nil {
		o.bad++
		if len(o.examples) < 5 {
			o.examples = append(o.examples, fmt.Sprintf("query %s: %v", c.queries[query].Name, verdict))
		}
	}
}

func (o *observation) String() string {
	return fmt.Sprintf("%5d searches, %d failed, %d incomplete, %d not as expected", o.sent, o.failed, o.incomplete, o.bad)
}

func (o *observation) problem() error {
	if o.sent == 0 {
		return errors.New("no searches were sent, so nothing was checked")
	}
	if o.bad > 0 {
		return fmt.Errorf("%d of %d answers were not as expected, such as\n  %s", o.bad, o.sent, strings.Join(o.examples, "\n  "))
	}
	return nil
}
