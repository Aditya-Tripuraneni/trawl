package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQuantile(t *testing.T) {
	upTo := func(n int) []time.Duration {
		var s []time.Duration
		for i := range n {
			s = append(s, time.Duration(i+1))
		}
		return s
	}
	for _, tc := range []struct {
		n, q int
		want time.Duration
	}{
		{0, 5000, 0},
		{1, 5000, 1}, {1, 9990, 1}, {1, 1, 1},
		{2, 5000, 1}, {2, 5001, 2},
		{3, 5000, 2},
		{100, 700, 7}, // 0.07*100 is a little over 7 in floating point
		{100, 9900, 99}, {100, 9990, 100}, {100, 10000, 100},
		{101, 9900, 100},
		{1000, 9990, 999}, {10_000, 9990, 9990},
	} {
		if got := quantile(upTo(tc.n), tc.q); got != tc.want {
			t.Errorf("quantile(1..%d, %d) = %d, want %d", tc.n, tc.q, got, tc.want)
		}
	}
}

// Checks the definition directly: at least the given share of values is at or
// below the quantile, and the next smaller value would not do.
func TestQuantileDefinition(t *testing.T) {
	for range 2000 {
		values := make([]time.Duration, 1+rand.IntN(300))
		for i := range values {
			values[i] = time.Duration(rand.IntN(50))
		}
		slices.Sort(values)
		q := 1 + rand.IntN(10000)
		got := quantile(values, q)
		atMost := func(v time.Duration) (n int) {
			for _, x := range values {
				if x <= v {
					n++
				}
			}
			return n
		}
		if atMost(got)*10000 < q*len(values) {
			t.Fatalf("quantile %d of %v is %d: too small", q, values, got)
		}
		if atMost(got-1)*10000 >= q*len(values) {
			t.Fatalf("quantile %d of %v is %d: too large", q, values, got)
		}
	}
}

func TestReportCounts(t *testing.T) {
	start := time.Unix(1000, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	refused := errors.New("refused")
	request := func(query, due, done int, o outcome, err error) sample {
		return sample{query: query, due: at(due), sent: at(due), reply: reply{at(done), o, err}}
	}
	m := &measurement{
		start: start,
		end:   at(1000),
		samples: []sample{
			request(0, -100, -50, ok, nil), // warm-up
			request(0, -100, 50, ok, nil),  // warm-up, answered in the measured time
			request(0, 0, 10, ok, nil),
			request(1, 0, 30, incomplete, nil),
			request(1, 0, 500, timedOut, errors.New("slow")),
			request(0, 0, 1, failed, refused),
			request(0, 0, 1, failed, refused),
			request(0, 990, 1010, ok, nil), // answered after the end
			request(0, 995, 999, interrupted, nil),
		},
	}
	r := newReport(&load{qps: 7}, []query{{Group: "b"}, {Group: "a"}}, m)

	want := group{Name: "all", Sent: 6, OK: 2, Incomplete: 1, Errors: 3, Timeouts: 1,
		Latency: latency{P50: 20, P90: 500, P99: 500, P999: 500, Max: 500}}
	if r.group != want {
		t.Errorf("all: got %+v, want %+v", r.group, want)
	}
	if r.AchievedQPS != 2 {
		t.Errorf("achieved %v/s, want the 2 complete answers that came in the measured second", r.AchievedQPS)
	}
	if len(r.Groups) != 2 || r.Groups[0].Name != "a" || r.Groups[0].Sent != 2 || r.Groups[1].Sent != 4 {
		t.Errorf("groups: got %+v", r.Groups)
	}
	if want := []errorCount{{"refused", 2}, {"slow", 1}}; !slices.Equal(r.ErrorMessages, want) {
		t.Errorf("error messages: got %v, want %v", r.ErrorMessages, want)
	}
	if r.Generator.FellBehind {
		t.Error("claims to have fallen behind although every request was sent on time")
	}
}

func TestReportSaysWhenTheGeneratorFellBehind(t *testing.T) {
	start := time.Unix(1000, 0)
	m := &measurement{start: start, end: start.Add(time.Second)}
	for range 100 {
		sent := start.Add(5 * time.Millisecond)
		m.samples = append(m.samples, sample{due: start, sent: sent, reply: reply{sent, ok, nil}})
	}
	r := newReport(&load{qps: 100}, []query{{Group: "g"}}, m)
	if !r.Generator.FellBehind || r.Generator.LagP99MS != 5 {
		t.Errorf("got %+v, want it to admit to being 5ms late", r.Generator)
	}
	var text bytes.Buffer
	if err := r.writeText(&text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "fell behind") {
		t.Errorf("no warning in the text report:\n%s", &text)
	}
}

func TestReportWarnsOfIncompleteAnswers(t *testing.T) {
	start := time.Unix(1000, 0)
	m := &measurement{start: start, end: start.Add(time.Second)}
	text := func(o outcome) string {
		m.samples = append(m.samples, sample{due: start, sent: start, reply: reply{start, o, nil}})
		var text bytes.Buffer
		if err := newReport(&load{qps: 1}, []query{{Group: "g"}}, m).writeText(&text); err != nil {
			t.Fatal(err)
		}
		return text.String()
	}
	if got := text(ok); strings.Contains(got, "WARNING") {
		t.Errorf("a warning although all answers are complete:\n%s", got)
	}
	if got := text(incomplete); !strings.Contains(got, "WARNING: 1 of 2 answers were incomplete") {
		t.Errorf("no warning of the incomplete answer:\n%s", got)
	}
}

func TestReportJSON(t *testing.T) {
	start := time.Unix(1000, 0)
	m := &measurement{start: start, end: start.Add(time.Second), samples: []sample{
		{due: start, sent: start, reply: reply{start.Add(1500 * time.Microsecond), ok, nil}},
	}}
	var out bytes.Buffer
	if err := newReport(&load{qps: 1}, []query{{Group: "g"}}, m).writeJSON(&out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sent    int                `json:"sent"`
		Latency map[string]float64 `json:"latency_ms"`
		Groups  []struct {
			Group   string             `json:"group"`
			Latency map[string]float64 `json:"latency_ms"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Sent != 1 || got.Latency["p99_9"] != 1.5 || len(got.Groups) != 1 || got.Groups[0].Group != "g" || got.Groups[0].Latency["p50"] != 1.5 {
		t.Errorf("got %+v from %s", got, &out)
	}
}

func TestReportWithoutRequests(t *testing.T) {
	r := newReport(&load{qps: 1}, nil, &measurement{})
	var text bytes.Buffer
	if err := errors.Join(r.writeText(&text), r.writeJSON(&text)); err != nil {
		t.Error(err)
	}
}
