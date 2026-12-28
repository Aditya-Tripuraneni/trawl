package main

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

// load says what to send and when. Either qps or clients is set.
type load struct {
	qps            float64
	maxOutstanding int // with qps
	clients        int
	warmup         time.Duration
	duration       time.Duration
	seed           uint64
}

// sample is one request.
type sample struct {
	query int
	due   time.Time // when it should have been sent
	sent  time.Time // when it was
	reply
}

func (s sample) latency() time.Duration { return s.at.Sub(s.due) }

// measurement is everything that happened, including the warm-up.
type measurement struct {
	samples    []sample
	start, end time.Time // the measured part
	heldBack   int       // measured requests that had to wait because of maxOutstanding
}

// run generates load from n queries until the time is up or ctx is done, and
// returns once every request has ended. send sends the query with the given
// index and must be safe for concurrent use.
func (l *load) run(ctx context.Context, n int, send func(ctx context.Context, query int) reply) *measurement {
	begin := time.Now()
	m := &measurement{start: begin.Add(l.warmup), end: begin.Add(l.warmup + l.duration)}
	if l.clients > 0 {
		l.runClosed(ctx, m, n, send)
	} else {
		l.runOpen(ctx, m, begin, n, send)
	}
	if ctx.Err() != nil {
		// Stopped by the user: report on the time that there was.
		m.end = slices.MinFunc([]time.Time{m.end, time.Now()}, time.Time.Compare)
	}
	return m
}

func (l *load) runOpen(ctx context.Context, m *measurement, begin time.Time, n int, send func(context.Context, int) reply) {
	random := rand.New(rand.NewPCG(l.seed, 0))
	slots := make(chan struct{}, l.maxOutstanding)
	replies := make(chan sample, l.maxOutstanding)
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		for s := range replies {
			m.samples = append(m.samples, s)
		}
	}()

	var requests sync.WaitGroup
	for i := 0; ; i++ {
		// Computed from the start each time, so that errors do not add up.
		due := begin.Add(time.Duration(math.Round(float64(i) / l.qps * float64(time.Second))))
		if !due.Before(m.end) || !sleepUntil(ctx, due) {
			break
		}
		select {
		case slots <- struct{}{}:
		default:
			if !due.Before(m.start) {
				m.heldBack++
			}
			slots <- struct{}{} // a request that is cancelled or times out makes room too
		}
		s := sample{query: random.IntN(n), due: due, sent: time.Now()}
		requests.Go(func() {
			s.reply = send(ctx, s.query)
			replies <- s
			<-slots
		})
	}
	requests.Wait()
	close(replies)
	<-collected
}

func (l *load) runClosed(ctx context.Context, m *measurement, n int, send func(context.Context, int) reply) {
	samples := make([][]sample, l.clients)
	var clients sync.WaitGroup
	for c := range l.clients {
		clients.Go(func() {
			random := rand.New(rand.NewPCG(l.seed, uint64(c)))
			for now := time.Now(); now.Before(m.end) && ctx.Err() == nil; now = time.Now() {
				s := sample{query: random.IntN(n), due: now, sent: now}
				s.reply = send(ctx, s.query)
				samples[c] = append(samples[c], s)
			}
		})
	}
	clients.Wait()
	m.samples = slices.Concat(samples...)
}

// sleepUntil returns at the given time, or returns false if ctx ends first.
//
// Operating systems wake sleepers late, on macOS by up to a tenth of the time
// slept, and that would be measured as the server's latency. Sleeping in ever
// shorter steps brings the error down from half a millisecond to about ten
// microseconds.
func sleepUntil(ctx context.Context, t time.Time) bool {
	const short = 100 * time.Microsecond
	for {
		left := time.Until(t)
		if left <= 0 {
			return ctx.Err() == nil
		}
		if left > short {
			left = left / 4 * 3
		}
		select {
		case <-time.After(left):
		case <-ctx.Done():
			return false
		}
	}
}
