package cluster

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// metrics are shared by all shards. Their labels come from the topology and
// from gRPC's fixed set of status codes, so the number of series is bounded.
type metrics struct {
	factory    promauto.Factory
	latency    *prometheus.HistogramVec
	errors     *prometheus.CounterVec
	backups    *prometheus.CounterVec
	backupWins *prometheus.CounterVec
	overBudget *prometheus.CounterVec
	failovers  *prometheus.CounterVec
}

// shardMetrics are the series of one shard. Creating them up front makes the
// counters start at zero instead of appearing with their first event, which
// Prometheus would not see as an increase.
type shardMetrics struct {
	latency    prometheus.ObserverVec // by replica
	errors     *prometheus.CounterVec // by replica and code
	backups    prometheus.Counter
	backupWins prometheus.Counter
	overBudget prometheus.Counter
	failovers  prometheus.Counter
}

func newMetrics(r prometheus.Registerer) *metrics {
	factory := promauto.With(r)
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return factory.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	return &metrics{
		factory: factory,
		latency: factory.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "trawl_replica_search_seconds",
			Help:    "Time a replica took to answer one search.",
			Buckets: prometheus.ExponentialBucketsRange(0.0005, 30, 16),
		}, []string{"shard", "replica"}),
		errors:     counter("trawl_replica_errors_total", "Failed requests to a replica by gRPC status code, or WrongShard if it answered for another part of the index.", "shard", "replica", "code"),
		backups:    counter("trawl_backup_requests_total", "Backup requests sent because a replica was slow.", "shard"),
		backupWins: counter("trawl_backup_wins_total", "Backup requests that answered first.", "shard"),
		overBudget: counter("trawl_backups_over_budget_total", "Backup requests put off because the budget was used up.", "shard"),
		failovers:  counter("trawl_failovers_total", "Requests sent to another replica because one failed.", "shard"),
	}
}

// forShard returns the series of one shard, and also exports how many of its
// replicas are in cooldown, read afresh at every scrape.
func (m *metrics) forShard(index int, b *balancer) *shardMetrics {
	labels := prometheus.Labels{"shard": strconv.Itoa(index)}
	m.factory.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "trawl_replicas_in_cooldown",
		Help:        "Replicas avoided because they failed several times in a row.",
		ConstLabels: labels,
	}, func() float64 { return float64(b.cooling()) })
	return &shardMetrics{
		latency:    m.latency.MustCurryWith(labels),
		errors:     m.errors.MustCurryWith(labels),
		backups:    m.backups.With(labels),
		backupWins: m.backupWins.With(labels),
		overBudget: m.overBudget.With(labels),
		failovers:  m.failovers.With(labels),
	}
}
