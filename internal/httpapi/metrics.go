package httpapi

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// How a search can end: the values of the outcome label.
const (
	outcomeComplete    = "complete"
	outcomeIncomplete  = "incomplete"
	outcomeInvalid     = "invalid"
	outcomeOverloaded  = "overloaded"
	outcomeUnavailable = "unavailable"
	outcomeTimeout     = "timeout"
	outcomeCancelled   = "cancelled"
	outcomeError       = "error"
)

type metrics struct {
	latency  prometheus.Histogram
	searches *prometheus.CounterVec
}

func newMetrics(r prometheus.Registerer) *metrics {
	factory := promauto.With(r)
	m := &metrics{
		latency: factory.NewHistogram(prometheus.HistogramOpts{
			Name:    "trawl_search_seconds",
			Help:    "Time to answer a search, complete or not, over all shards.",
			Buckets: prometheus.ExponentialBucketsRange(0.0005, 30, 16),
		}),
		searches: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "trawl_searches_total",
			Help: "Searches by how they ended.",
		}, []string{"outcome"}),
	}
	for _, outcome := range []string{
		outcomeComplete, outcomeIncomplete, outcomeInvalid, outcomeOverloaded,
		outcomeUnavailable, outcomeTimeout, outcomeCancelled, outcomeError,
	} {
		m.searches.WithLabelValues(outcome) // so that each starts at zero
	}
	return m
}
