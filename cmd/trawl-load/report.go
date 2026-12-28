package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"text/tabwriter"
	"time"
)

// maxLag is how late requests may be sent, at the 99th percentile, before the
// results are called into question.
const maxLag = time.Millisecond

// report is what the JSON output holds. Only requests due after the warm-up are
// counted.
type report struct {
	TargetQPS       float64 `json:"target_qps,omitempty"`
	ClosedClients   int     `json:"closed_clients,omitempty"`
	WarmupSeconds   float64 `json:"warmup_seconds"`
	MeasuredSeconds float64 `json:"measured_seconds"`
	Seed            uint64  `json:"seed"`

	// Complete answers that arrived during the measured time, per second.
	AchievedQPS float64 `json:"achieved_qps"`
	group
	Groups []group `json:"groups"`

	// The most frequent error messages first.
	ErrorMessages []errorCount `json:"error_messages,omitempty"`
	Generator     generator    `json:"generator"`
}

// group is the results for one group of queries, or for all of them.
type group struct {
	Name       string `json:"group"`
	Sent       int    `json:"sent"`
	OK         int    `json:"ok"`
	Incomplete int    `json:"incomplete"`
	Errors     int    `json:"errors"`   // including timeouts
	Timeouts   int    `json:"timeouts"` // a part of the errors
	// Latency covers answers and timeouts. A timeout counts with the time spent
	// waiting, since leaving it out would make a slow server look faster. Other
	// errors are left out, since a quick refusal would do the same.
	Latency latency `json:"latency_ms"`
}

// latency holds exact quantiles in milliseconds.
type latency struct {
	P50  float64 `json:"p50"`
	P90  float64 `json:"p90"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p99_9"`
	Max  float64 `json:"max"`
}

type errorCount struct {
	Message string `json:"message"`
	Count   int    `json:"count"`
}

// generator tells whether trawl-load itself kept to the schedule. Lateness is
// part of the reported latencies, so they would look worse than they are.
type generator struct {
	FellBehind bool    `json:"fell_behind"`
	LagP99MS   float64 `json:"lag_p99_ms"`
	LagMaxMS   float64 `json:"lag_max_ms"`
	HeldBack   int     `json:"held_back"` // sent late because of -max-outstanding
}

func newReport(l *load, queries []query, m *measurement) *report {
	r := &report{
		TargetQPS:       l.qps,
		ClosedClients:   l.clients,
		WarmupSeconds:   l.warmup.Seconds(),
		MeasuredSeconds: max(m.end.Sub(m.start), 0).Seconds(),
		Seed:            l.seed,
	}
	var (
		all      []sample
		byGroup  = make(map[string][]sample)
		messages = make(map[string]int)
		lags     []time.Duration
		answers  int
	)
	for _, s := range m.samples {
		if s.outcome == ok && !s.at.Before(m.start) && s.at.Before(m.end) {
			answers++
		}
		if s.due.Before(m.start) || s.outcome == interrupted {
			continue
		}
		q := queries[s.query]
		all = append(all, s)
		byGroup[q.Group] = append(byGroup[q.Group], s)
		lags = append(lags, s.sent.Sub(s.due))
		if s.err != nil {
			messages[s.err.Error()]++
		}
	}
	if r.MeasuredSeconds > 0 {
		r.AchievedQPS = float64(answers) / r.MeasuredSeconds
	}
	r.group = newGroup("all", all)
	for _, name := range slices.Sorted(maps.Keys(byGroup)) {
		r.Groups = append(r.Groups, newGroup(name, byGroup[name]))
	}
	for message, n := range messages {
		r.ErrorMessages = append(r.ErrorMessages, errorCount{message, n})
	}
	slices.SortFunc(r.ErrorMessages, func(a, b errorCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Message, b.Message))
	})

	slices.Sort(lags)
	lag := quantile(lags, 9900)
	r.Generator = generator{
		FellBehind: m.heldBack > 0 || lag > maxLag,
		LagP99MS:   milliseconds(lag),
		LagMaxMS:   milliseconds(quantile(lags, 10000)),
		HeldBack:   m.heldBack,
	}
	return r
}

func newGroup(name string, samples []sample) group {
	g := group{Name: name, Sent: len(samples)}
	var latencies []time.Duration
	for _, s := range samples {
		switch s.outcome {
		case ok:
			g.OK++
		case incomplete:
			g.Incomplete++
		case timedOut:
			g.Errors++
			g.Timeouts++
		case failed:
			g.Errors++
			continue
		}
		latencies = append(latencies, s.latency())
	}
	slices.Sort(latencies)
	g.Latency = latency{
		P50:  milliseconds(quantile(latencies, 5000)),
		P90:  milliseconds(quantile(latencies, 9000)),
		P99:  milliseconds(quantile(latencies, 9900)),
		P999: milliseconds(quantile(latencies, 9990)),
		Max:  milliseconds(quantile(latencies, 10000)),
	}
	return g
}

// quantile returns the smallest value that at least q ten-thousandths of the
// sorted values do not exceed, and 0 if there are no values. It is always one of
// the values, never interpolated. q is a whole number because 0.07*100, for one,
// is more than 7 in floating point, and would pick the wrong value.
func quantile(sorted []time.Duration, q int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := (len(sorted)*q + 9999) / 10000 // rounded up
	return sorted[max(rank, 1)-1]
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (r *report) writeJSON(w io.Writer) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(r)
}

func (r *report) writeText(w io.Writer) error {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	if r.ClosedClients > 0 {
		fmt.Fprintf(t, "%d clients back to back", r.ClosedClients)
	} else {
		fmt.Fprintf(t, "%g requests/s on a fixed schedule", r.TargetQPS)
	}
	fmt.Fprintf(t, ", measured for %.1fs after %.1fs of warm-up\n", r.MeasuredSeconds, r.WarmupSeconds)
	fmt.Fprintf(t, "%.1f complete answers/s\n\n", r.AchievedQPS)

	fmt.Fprintln(t, "\tsent\tok\tincomplete\terrors\ttimeouts\tp50 ms\tp90 ms\tp99 ms\tp99.9 ms\tmax ms\t")
	for _, g := range append([]group{r.group}, r.Groups...) {
		l := g.Latency
		fmt.Fprintf(t, "%s\t%d\t%d\t%d\t%d\t%d\t%.2f\t%.2f\t%.2f\t%.2f\t%.2f\t\n",
			g.Name, g.Sent, g.OK, g.Incomplete, g.Errors, g.Timeouts, l.P50, l.P90, l.P99, l.P999, l.Max)
	}
	fmt.Fprintln(t)

	for i, e := range r.ErrorMessages {
		if i == 5 {
			fmt.Fprintf(t, "and %d other kinds of error\n", len(r.ErrorMessages)-i)
			break
		}
		fmt.Fprintf(t, "%d times: %s\n", e.Count, e.Message)
	}
	if r.Incomplete > 0 {
		fmt.Fprintf(t, "WARNING: %d of %d answers were incomplete. The server did less work for them, so the latencies above may be too low.\n",
			r.Incomplete, r.OK+r.Incomplete)
	}
	if g := r.Generator; g.FellBehind {
		fmt.Fprintf(t, "WARNING: trawl-load fell behind its schedule, so the latencies above are too high.\n")
		fmt.Fprintf(t, "Requests were sent up to %.2f ms late (p99 %.2f ms); %d had to wait because of -max-outstanding.\n", g.LagMaxMS, g.LagP99MS, g.HeldBack)
	}
	return t.Flush()
}
