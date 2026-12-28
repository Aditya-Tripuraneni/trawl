package main

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// after answers every request after d.
func after(d time.Duration) func(context.Context, int) reply {
	return func(ctx context.Context, _ int) reply {
		select {
		case <-time.After(d):
			return reply{time.Now(), ok, nil}
		case <-ctx.Done():
			return reply{time.Now(), interrupted, nil}
		}
	}
}

func TestOpenLoopKeepsToTheSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &load{qps: 300, maxOutstanding: 1000, warmup: time.Second, duration: 10 * time.Second, seed: 1}
		begin := time.Now()
		// Slower than the time between requests, which must not matter.
		m := l.run(t.Context(), 5, after(700*time.Millisecond))

		if len(m.samples) != 3300 {
			t.Fatalf("sent %d requests, want 300/s for 11s", len(m.samples))
		}
		slices.SortFunc(m.samples, func(a, b sample) int { return a.due.Compare(b.due) })
		for i, s := range m.samples {
			want := (time.Duration(i)*time.Second + 150) / 300 // rounded
			if got := s.due.Sub(begin); got != want {
				t.Fatalf("request %d was due at %v, want %v", i, got, want)
			}
			if s.sent != s.due {
				t.Fatalf("request %d was sent %v late", i, s.sent.Sub(s.due))
			}
			if s.latency() != 700*time.Millisecond {
				t.Fatalf("request %d took %v, want 700ms", i, s.latency())
			}
		}
		if m.heldBack != 0 {
			t.Errorf("%d requests held back", m.heldBack)
		}
	})
}

// The reason for an open loop: while the server is stuck for a second, 100
// requests become due, and all of them have to show up as slow.
func TestStallIsNotHidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		stallStart, stallEnd := begin.Add(4*time.Second), begin.Add(5*time.Second)
		send := func(ctx context.Context, q int) reply {
			if now := time.Now(); !now.Before(stallStart) && now.Before(stallEnd) {
				time.Sleep(stallEnd.Sub(now))
			}
			return after(time.Millisecond)(ctx, q)
		}
		l := &load{qps: 100, maxOutstanding: 1000, duration: 10 * time.Second}
		r := newReport(l, []query{{Group: "g"}}, l.run(t.Context(), 1, send))

		// Of 1000 requests, 900 take 1ms. The others had to wait for the end of the
		// stall as well, for 1s, 990ms, 980ms and so on.
		if want := (latency{P50: 1, P90: 1, P99: 901, P999: 991, Max: 1001}); r.Latency != want {
			t.Errorf("latency: got %+v, want %+v", r.Latency, want)
		}
	})
}

func TestTooManyOutstandingRequestsAreSentLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running, most atomic.Int64
		send := func(ctx context.Context, q int) reply {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			return after(100*time.Millisecond)(ctx, q)
		}
		// Room for 50 requests/s, half of what is asked for.
		l := &load{qps: 100, maxOutstanding: 5, duration: time.Second}
		m := l.run(t.Context(), 1, send)
		if most.Load() != 5 {
			t.Errorf("%d requests at once, want 5", most.Load())
		}
		if len(m.samples) != 100 {
			t.Errorf("sent %d requests, want all 100 sooner or later", len(m.samples))
		}
		r := newReport(l, []query{{Group: "g"}}, m)
		if r.Generator.HeldBack == 0 || !r.Generator.FellBehind {
			t.Errorf("the report does not say that requests were held back: %+v", r.Generator)
		}
		// The last request was due at 990ms but had to queue behind the others
		// until 1900ms. That wait is latency too.
		if r.Latency.Max < 900 {
			t.Errorf("max latency %vms leaves out the time spent waiting to be sent", r.Latency.Max)
		}
	})
}

func TestClosedLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &load{clients: 8, warmup: time.Second, duration: 5 * time.Second}
		r := newReport(l, []query{{Group: "g"}}, l.run(t.Context(), 1, after(10*time.Millisecond)))
		if r.AchievedQPS != 800 {
			t.Errorf("throughput %v/s, want 800/s from 8 clients at 10ms each", r.AchievedQPS)
		}
		if r.Sent != 4000 || r.Latency.P50 != 10 || r.Latency.Max != 10 {
			t.Errorf("got %+v, want 4000 requests of 10ms", r.group)
		}
	})
}

func TestSameSeedSendsTheSameQueries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sequence := func(seed uint64) []int {
			var mu sync.Mutex
			var got []int
			l := &load{qps: 100, maxOutstanding: 10, duration: time.Second, seed: seed}
			l.run(t.Context(), 1000, func(_ context.Context, q int) reply {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, q)
				return reply{time.Now(), ok, nil}
			})
			return got
		}
		if !slices.Equal(sequence(7), sequence(7)) {
			t.Error("two runs with the same seed differ")
		}
		if slices.Equal(sequence(7), sequence(8)) {
			t.Error("two runs with different seeds are the same")
		}
	})
}

func TestInterruptEndsTheRunAndKeepsTheResults(t *testing.T) {
	for name, l := range map[string]*load{
		"open":   {qps: 100, maxOutstanding: 100, duration: time.Hour},
		"closed": {clients: 5, duration: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second+time.Millisecond)
				defer cancel()
				start := time.Now()
				r := newReport(l, []query{{Group: "g"}}, l.run(ctx, 1, after(50*time.Millisecond)))
				if elapsed := time.Since(start); elapsed > 11*time.Second {
					t.Errorf("went on for %v", elapsed)
				}
				if r.MeasuredSeconds < 10 || r.MeasuredSeconds > 11 {
					t.Errorf("measured %vs, want the 10s before the interrupt", r.MeasuredSeconds)
				}
				if r.Errors != 0 || r.OK < 990 || r.AchievedQPS < 99 || r.AchievedQPS > 101 {
					t.Errorf("got %+v at %v/s, want about 100/s and no errors", r.group, r.AchievedQPS)
				}
			})
		})
	}
}
