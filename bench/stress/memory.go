package main

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// memory follows how much memory the servers use: the query server, and the
// largest of the shard processes. That includes the pages of the index which a
// shard has read, so it grows at first, up to the size of the segment.
type memory struct {
	mu     sync.Mutex
	server []int64 // bytes, one per sample
	shard  []int64
}

const sampleEvery = time.Second

func (m *memory) watch(ctx context.Context, d *disruptor) error {
	for {
		if err := m.sample(d); err != nil {
			return err
		}
		if !sleep(ctx, sampleEvery) {
			return nil
		}
	}
}

func (m *memory) sample(d *disruptor) error {
	server, err := residentBytes(d.cluster.Server.Pid())
	if err != nil {
		return err
	}
	var largest int64
	for shard, replicas := range d.cluster.Replicas {
		for i, r := range replicas {
			if !d.locks[shard][i].TryLock() {
				continue // being replaced
			}
			size, err := residentBytes(r.Pid())
			d.locks[shard][i].Unlock()
			if err != nil {
				return err
			}
			largest = max(largest, size)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.server = append(m.server, server)
	m.shard = append(m.shard, largest)
	return nil
}

func residentBytes(pid int) (int64, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, fmt.Errorf("memory of process %d: %w", pid, err)
	}
	kib, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return kib << 10, err
}

func (m *memory) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("memory: query server %s; largest shard process %s", course(m.server), course(m.shard))
}

func course(samples []int64) string {
	if len(samples) == 0 {
		return "unknown"
	}
	highest := samples[0]
	for _, s := range samples {
		highest = max(highest, s)
	}
	at := func(quarter int) int64 { return samples[(len(samples)-1)*quarter/4] >> 20 }
	return fmt.Sprintf("%d, %d, %d, %d, %d MB at each quarter, highest %d MB", at(0), at(1), at(2), at(3), at(4), highest>>20)
}
