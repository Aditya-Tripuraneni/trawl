package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Config describes a cluster and how to treat its replicas. DefaultConfig
// gives a good starting point.
type Config struct {
	Shards Topology
	Backup BackupPolicy

	// After CooldownAfter failures in a row a replica is avoided for Cooldown. One
	// that has answered nothing for 3 s, while backups to other replicas did, is
	// taken to fail.
	CooldownAfter int
	Cooldown      time.Duration

	// WatchInterval is how often each replica is asked which generations of the
	// index it has. 0 means only once, for replicas that never change over.
	WatchInterval time.Duration

	// Metrics receives the cluster's metrics. Nil leaves them unregistered.
	Metrics prometheus.Registerer
	// Log receives changes in replica health. Nil discards them.
	Log *slog.Logger
	// Dial opens a connection to a replica. Nil means TCP.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
}

// BackupPolicy decides when a request that is taking long is also sent to a
// second replica. The technique is the "hedged request" of Dean and Barroso,
// "The Tail at Scale" (2013).
type BackupPolicy struct {
	// Budget caps backups as a fraction of searches, from 0 to 1. On top of that,
	// each shard may get two a second and a burst of ten. Without a cap, a
	// cluster that is slow because it is overloaded would be sent up to twice the
	// work. Asking another replica after one had no room counts as a
	// backup too. 0 switches both off.
	Budget float64
	// Percentile, between 0 and 1, sets how long to wait for the first replica:
	// that percentile of recent latency, but at least MinDelay and at most
	// MaxDelay. Equal bounds make the delay fixed.
	Percentile         float64
	MinDelay, MaxDelay time.Duration
}

// DefaultConfig returns the settings for a cluster on one local network.
func DefaultConfig(shards Topology) Config {
	return Config{
		Shards: shards,
		Backup: BackupPolicy{
			// By definition 5% of searches take longer than the 95th percentile, so
			// that much is used up on an ordinary day. The rest is for a bad one.
			Budget:     0.10,
			Percentile: 0.95,
			MinDelay:   time.Millisecond,
			MaxDelay:   500 * time.Millisecond,
		},
		CooldownAfter: 3,
		Cooldown:      5 * time.Second,
		WatchInterval: time.Second,
	}
}

func (c *Config) validate() error {
	if err := c.Shards.validate(); err != nil {
		return err
	}
	// Written so that NaN is refused too.
	if !(c.Backup.Budget >= 0 && c.Backup.Budget <= 1) {
		return fmt.Errorf("backup budget %v is not between 0 and 1", c.Backup.Budget)
	}
	if !(c.Backup.Percentile > 0 && c.Backup.Percentile < 1) {
		return fmt.Errorf("backup percentile %v is not between 0 and 1", c.Backup.Percentile)
	}
	if c.Backup.MinDelay <= 0 || c.Backup.MaxDelay < c.Backup.MinDelay {
		return fmt.Errorf("backup delay bounds %v and %v are not positive and in order", c.Backup.MinDelay, c.Backup.MaxDelay)
	}
	if c.CooldownAfter < 1 {
		return errors.New("a replica must be allowed at least one failure before its cooldown")
	}
	if c.Cooldown < 0 {
		return errors.New("cooldown is negative")
	}
	if c.WatchInterval < 0 {
		return errors.New("watch interval is negative")
	}
	return nil
}
