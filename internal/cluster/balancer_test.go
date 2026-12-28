package cluster

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestBalancerPrefersTheLessLoaded(t *testing.T) {
	b := newBalancer(2, 3, time.Second)
	first, _ := b.acquire(make([]bool, 2), true)
	for range 20 {
		i, ok := b.acquire(make([]bool, 2), true)
		if !ok || i == first {
			t.Fatalf("picked %d, which already has a request in flight", i)
		}
		b.release(i, succeeded)
	}
}

func TestBalancerSkipsTriedReplicas(t *testing.T) {
	b := newBalancer(3, 3, time.Second)
	tried := make([]bool, 3)
	for range tried {
		i, ok := b.acquire(tried, true)
		if !ok || tried[i] {
			t.Fatalf("got replica %d, ok %v, with %v tried", i, ok, tried)
		}
		tried[i] = true
	}
	if i, ok := b.acquire(tried, true); ok {
		t.Errorf("got replica %d after all were tried", i)
	}
}

func TestBalancerCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const failures, cooldown = 3, 10 * time.Second
		b := newBalancer(2, failures, cooldown)
		onlyFirst, onlySecond := []bool{false, true}, []bool{true, false}

		for range failures {
			b.acquire(onlyFirst, true)
			b.release(0, failed)
		}
		if got := b.cooling(); got != 1 {
			t.Fatalf("%d replicas cooling, want 1", got)
		}
		for range 20 {
			i, _ := b.acquire(make([]bool, 2), true)
			if i != 1 {
				t.Fatal("picked a cooling replica while a good one was free")
			}
			b.release(i, succeeded)
		}
		if i, ok := b.acquire(onlyFirst, false); ok {
			t.Fatalf("got replica %d although it is cooling and no last resort was asked for", i)
		}
		if i, ok := b.acquire(onlyFirst, true); !ok || i != 0 {
			t.Fatal("refused a cooling replica as a last resort")
		}
		b.release(0, abandoned)

		// Once the cooldown is over exactly one request at a time may try it.
		time.Sleep(cooldown)
		b.acquire(onlySecond, true) // makes the first replica the less loaded one
		if i, _ := b.acquire(make([]bool, 2), true); i != 0 {
			t.Fatal("no trial after the cooldown")
		}
		if i, _ := b.acquire(make([]bool, 2), true); i != 1 {
			t.Fatal("second request sent while the trial was undecided")
		}

		// A failed trial starts the cooldown again; a successful one ends it.
		b.release(0, failed)
		if i, _ := b.acquire(make([]bool, 2), true); i != 1 {
			t.Fatal("picked a replica whose trial had just failed")
		}
		time.Sleep(cooldown)
		b.acquire(onlyFirst, true)
		b.release(0, succeeded)
		if got := b.cooling(); got != 0 {
			t.Errorf("%d replicas cooling after a successful trial, want 0", got)
		}
	})
}

func TestBalancerCooldownOfASilentReplica(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const cooldown = 5 * time.Second
		b := newBalancer(2, 3, cooldown)
		onlyFirst := []bool{false, true}
		request := func(o outcome) (sent bool) {
			if _, sent = b.acquire(onlyFirst, false); sent {
				b.release(0, o)
			}
			return sent
		}
		pause := func() {
			t.Helper()
			for range 100 {
				if !request(outrun) {
					t.Fatal("cooldown because of a short pause")
				}
			}
		}

		pause()
		time.Sleep(maxSilence - 1)
		pause()
		request(succeeded)
		time.Sleep(time.Hour) // without traffic, which is no silence
		pause()

		time.Sleep(maxSilence)
		for range 3 {
			request(outrun)
		}
		if b.cooling() != 1 {
			t.Fatal("no cooldown for a replica that has long been silent")
		}

		// The trial is outrun as well, and must not be followed by another at once.
		for range 3 {
			time.Sleep(cooldown)
			trials := 0
			for range 100 {
				if request(outrun) {
					trials++
				}
			}
			if trials != 1 {
				t.Errorf("%d trials after a cooldown, want 1", trials)
			}
		}
		time.Sleep(cooldown)
		request(succeeded)
		if b.cooling() != 0 {
			t.Error("still in cooldown after an answer")
		}
	})
}

func TestBalancerCountsOnlyFailuresInARow(t *testing.T) {
	b := newBalancer(1, 2, time.Minute)
	for _, o := range []outcome{failed, succeeded, failed, abandoned, succeeded, failed} {
		b.acquire(make([]bool, 1), true)
		b.release(0, o)
	}
	if got := b.cooling(); got != 0 {
		t.Errorf("%d replicas cooling, want 0: no two failures were in a row", got)
	}
}
