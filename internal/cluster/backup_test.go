package cluster

import (
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"
)

func TestDelayTrackerFollowsPercentile(t *testing.T) {
	d := newDelayTracker(BackupPolicy{Percentile: 0.95, MinDelay: time.Millisecond, MaxDelay: time.Second})
	if got := d.current(); got != time.Second {
		t.Errorf("before any sample: got %v, want the ceiling", got)
	}

	for _, i := range rand.Perm(delayWindow) {
		d.observe(time.Duration(i+1) * 100 * time.Microsecond)
	}
	want := time.Duration(delayWindow*95/100+1) * 100 * time.Microsecond
	if got := d.current(); got != want {
		t.Errorf("got %v, want %v", got, want)
	}

	// A full window of new samples replaces the old ones entirely.
	for range delayWindow {
		d.observe(7 * time.Millisecond)
	}
	if got := d.current(); got != 7*time.Millisecond {
		t.Errorf("after latency changed: got %v, want 7ms", got)
	}
}

func TestDelayTrackerStaysInBounds(t *testing.T) {
	d := newDelayTracker(BackupPolicy{Percentile: 0.5, MinDelay: 5 * time.Millisecond, MaxDelay: 50 * time.Millisecond})
	for range delayWindow {
		d.observe(time.Microsecond)
	}
	if got := d.current(); got != 5*time.Millisecond {
		t.Errorf("fast replicas: got %v, want the floor", got)
	}
	for range delayWindow {
		d.observe(time.Minute)
	}
	if got := d.current(); got != 50*time.Millisecond {
		t.Errorf("slow replicas: got %v, want the ceiling", got)
	}
}

func TestBudgetLimitsBackupsToAFraction(t *testing.T) {
	b := newBudget(0.1)
	const searches = 1000
	spent := 0
	for range searches {
		b.earn()
		if b.spend() {
			spent++
		}
	}
	want := backupBurst + searches/10
	if spent < want-1 || spent > want {
		t.Errorf("spent %d, want about %d", spent, want)
	}
}

func TestBudgetGrowsWithTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBudget(0.1)
		for b.spend() { // uses up the burst
		}
		spent := 0
		const seconds = 10
		for range seconds * 1000 {
			time.Sleep(time.Millisecond)
			if b.spend() {
				spent++
			}
		}
		if want := seconds * backupsPerSecond; spent < want-1 || spent > want {
			t.Errorf("spent %d in %d s without a search, want about %d", spent, seconds, want)
		}
	})
}

func TestBudgetDoesNotSaveUpForever(t *testing.T) {
	b := newBudget(0.5)
	for range 10_000 {
		b.earn()
	}
	spent := 0
	for b.spend() {
		spent++
	}
	if spent != backupBurst {
		t.Errorf("spent %d after a quiet spell, want at most %d", spent, backupBurst)
	}
}
