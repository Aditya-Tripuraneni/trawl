package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// load is a crowd of clients. Each sends one search after another.
type load struct {
	clients int
	// think is how long a client waits before its next search, on average.
	think time.Duration
	// leaveWithin makes every client hang up after a random time up to this,
	// without waiting for the answer. 0 means that all of them stay.
	leaveWithin time.Duration
}

const (
	// afterRefusal is how long a refused client waits. The server asks for a
	// second; these are pushier, but not so much that this program needs more
	// of the machine than the servers do.
	afterRefusal = 100 * time.Millisecond
	// patience is longer than the server may ever take. A search without an
	// answer by then hangs.
	patience = 45 * time.Second
)

// outcome is what became of one search.
type outcome string

const (
	right      outcome = "right"
	incomplete outcome = "incomplete" // but says so, and is right about the rest
	mixed      outcome = "mixed"      // from both generations, but says so, and lacks nothing
	// mixedWithGaps is both of these.
	mixedWithGaps outcome = "mixed, incomplete"
	overloaded    outcome = "refused"
	timedOut      outcome = "timed out"
	unavailable   outcome = "unavailable"
	left          outcome = "left" // the client did
	wrong         outcome = "WRONG"
	failed        outcome = "FAILED"
)

// tally counts outcomes. It is safe for concurrent use.
type tally struct {
	mu       sync.Mutex
	counts   map[outcome]int
	times    map[outcome][]time.Duration
	examples map[outcome][]string
	elapsed  time.Duration
}

func newTally() *tally {
	return &tally{counts: map[outcome]int{}, times: map[outcome][]time.Duration{}, examples: map[outcome][]string{}}
}

func (t *tally) add(o outcome, took time.Duration, example string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.counts[o]++
	t.times[o] = append(t.times[o], took)
	if example != "" && len(t.examples[o]) < 3 {
		t.examples[o] = append(t.examples[o], example)
	}
}

// perSecond returns the rate of right and complete answers.
func (t *tally) perSecond() float64 { return float64(t.counts[right]) / t.elapsed.Seconds() }

func (t *tally) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%.0f right answers/s", t.perSecond())
	for _, o := range slices.Sorted(maps.Keys(t.counts)) {
		s := harness.Summarize(t.times[o])
		fmt.Fprintf(&b, "\n    %-17s %8d   p50 %.1f ms, p99 %.1f ms, max %.1f ms", o, s.Count, s.P50, s.P99, s.Max)
	}
	return b.String()
}

// problems lists the outcomes that must not happen, apart from those allowed.
func (t *tally) problems(allowed []outcome) []error {
	var errs []error
	if t.counts[right] == 0 && !slices.Contains(allowed, left) {
		errs = append(errs, errors.New("not one search got a right answer"))
	}
	for o, n := range t.counts {
		if o != right && !slices.Contains(allowed, o) {
			errs = append(errs, fmt.Errorf("%d searches: %s, such as\n    %s", n, o, strings.Join(t.examples[o], "\n    ")))
		}
	}
	return errs
}

// run sends searches for the given time, judges every answer, and returns once
// the last client is done.
func (l load) run(ctx context.Context, url string, truth *truth, d time.Duration) (*tally, error) {
	transport := &http.Transport{MaxIdleConnsPerHost: l.clients, DisableCompression: true}
	defer transport.CloseIdleConnections()
	client, err := api.NewClient(url, &http.Client{Transport: transport})
	if err != nil {
		return nil, err
	}
	t := newTally()
	start := time.Now()
	end := start.Add(d)
	var clients sync.WaitGroup
	for i := range l.clients {
		clients.Go(func() {
			// Not all in the same instant: the kernel's queue for new connections
			// is short, and it is not what is being tested.
			first := time.Duration(i) * time.Second / time.Duration(l.clients)
			for pause := first; sleep(ctx, pause) && time.Now().Before(end); {
				o := l.search(ctx, client, truth, t)
				pause = time.Duration(rand.Int64N(2*int64(l.think) + 1))
				if !slices.Contains([]outcome{right, incomplete, mixed, mixedWithGaps, left}, o) {
					pause = max(pause, afterRefusal)
				}
			}
		})
	}
	clients.Wait()
	t.elapsed = time.Since(start)
	return t, ctx.Err()
}

func (l load) search(ctx context.Context, client *api.Client, truth *truth, t *tally) outcome {
	query := rand.IntN(len(queries))
	stay := patience
	if l.leaveWithin > 0 {
		stay = time.Duration(rand.Int64N(int64(l.leaveWithin)))
	}
	searchCtx, cancel := context.WithTimeout(ctx, stay)
	defer cancel()
	start := time.Now()
	resp, err := client.Search(searchCtx, queries[query].API(maxFiles, 1))
	took := time.Since(start)
	if ctx.Err() != nil {
		return left // the whole test was stopped
	}
	o, why := classify(truth, query, resp, err)
	if o == failed && l.leaveWithin > 0 && errors.Is(err, context.DeadlineExceeded) {
		o, why = left, ""
	}
	if why != "" {
		why = fmt.Sprintf("query %q after %v: %s", queries[query].Name, took.Round(time.Millisecond), why)
	}
	t.add(o, took, why)
	return o
}

func classify(truth *truth, query int, resp *api.SearchResponse, err error) (o outcome, why string) {
	if refusal, ok := errors.AsType[*api.Error](err); ok {
		switch refusal.Code {
		case api.CodeOverloaded:
			return overloaded, err.Error()
		case api.CodeTimeout:
			return timedOut, err.Error()
		case api.CodeUnavailable:
			return unavailable, err.Error()
		}
	}
	if err != nil {
		return failed, err.Error()
	}
	switch o, err = truth.judge(query, resp); o {
	case right:
		return right, ""
	case wrong:
		return wrong, err.Error()
	default:
		return o, fmt.Sprintf("%+v", resp.Problems)
	}
}

// sleep returns false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
