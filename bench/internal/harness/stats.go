package harness

import (
	"math"
	"slices"
	"time"
)

// Summary describes a set of latencies, in milliseconds.
type Summary struct {
	Count int     `json:"count"`
	Mean  float64 `json:"mean_ms"`
	P50   float64 `json:"p50_ms"`
	P90   float64 `json:"p90_ms"`
	P99   float64 `json:"p99_ms"`
	P999  float64 `json:"p99_9_ms"`
	Max   float64 `json:"max_ms"`
}

// Summarize computes a Summary. It does not change latencies.
func Summarize(latencies []time.Duration) Summary {
	if len(latencies) == 0 {
		return Summary{}
	}
	sorted := slices.Sorted(slices.Values(latencies))
	var sum time.Duration
	for _, l := range sorted {
		sum += l
	}
	return Summary{
		Count: len(sorted),
		Mean:  Millis(sum) / float64(len(sorted)),
		P50:   Millis(percentile(sorted, 0.50)),
		P90:   Millis(percentile(sorted, 0.90)),
		P99:   Millis(percentile(sorted, 0.99)),
		P999:  Millis(percentile(sorted, 0.999)),
		Max:   Millis(sorted[len(sorted)-1]),
	}
}

// percentile uses the nearest-rank method, so the result is always a latency
// that was measured. sorted must not be empty.
func percentile(sorted []time.Duration, p float64) time.Duration {
	// Rounding first absorbs the error of, for example, 0.99*100.
	rank := int(math.Ceil(math.Round(p*float64(len(sorted))*1e6) / 1e6))
	return sorted[max(rank, 1)-1]
}

// Millis converts d to milliseconds, keeping fractions.
func Millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
