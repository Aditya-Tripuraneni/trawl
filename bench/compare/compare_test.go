package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

func TestZoektQuery(t *testing.T) {
	for _, test := range []struct {
		query harness.Query
		want  string
	}{
		{harness.Query{Pattern: `foo\(`}, `case:yes content:"foo\\("`},
		{harness.Query{Pattern: `a "b" (`, Literal: true}, `case:yes content:"a \"b\" \\("`},
		{harness.Query{Pattern: `x`, CaseInsensitive: true}, `case:no content:"x"`},
	} {
		if got := zoektQuery(test.query); got != test.want {
			t.Errorf("%+v: got %s, want %s", test.query, got, test.want)
		}
	}
}

func TestCheckAgreement(t *testing.T) {
	query := func(name string, trawl, rg answer) queryResult {
		return queryResult{Query: harness.Query{Name: name}, Answers: map[string]answer{"trawl": trawl, "ripgrep": rg}}
	}
	same := query("same", answer{1, 2}, answer{1, 2})
	if err := checkAgreement([]queryResult{same}); err != nil {
		t.Error(err)
	}
	err := checkAgreement([]queryResult{same, query("lines", answer{1, 2}, answer{1, 3}), query("files", answer{1, 2}, answer{2, 2})})
	if err == nil || !strings.Contains(err.Error(), "lines") || !strings.Contains(err.Error(), "files") || strings.Contains(err.Error(), "same:") {
		t.Errorf("want an error that lists the two bad queries, got %v", err)
	}
}

func TestRipgrepEngine(t *testing.T) {
	program, err := exec.LookPath("rg")
	if err != nil {
		t.Skip("ripgrep is not installed")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"a.c":         "foo\nbar\nfoo foo\n",
		".hidden":     "foo",
		".gitignore":  "ignored\n",
		"ignored":     "foo\n",
		"latin1":      "foo \xe9\n",
		"sub/other.c": "nothing\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rg := &ripgrepEngine{program: program, dir: dir, threads: 2}
	for _, test := range []struct {
		query harness.Query
		want  answer
	}{
		{harness.Query{Pattern: "foo"}, answer{Files: 4, Lines: 5}},
		{harness.Query{Pattern: "FOO", Literal: true, CaseInsensitive: true}, answer{Files: 4, Lines: 5}},
		{harness.Query{Pattern: "absent"}, answer{}},
		{harness.Query{Pattern: "-x", Literal: true}, answer{}},
	} {
		got, elapsed, err := rg.search(t.Context(), test.query)
		if err != nil || got != test.want || elapsed <= 0 {
			t.Errorf("%+v: got %+v in %v, error %v, want %+v", test.query, got, elapsed, err, test.want)
		}
	}
	if _, _, err := rg.search(t.Context(), harness.Query{Pattern: "("}); err == nil {
		t.Error("a bad pattern gave no error")
	}
}

// fakeEngine answers at once and records the order of its queries.
type fakeEngine struct {
	label string
	order *[]string
	found answer
}

func (e *fakeEngine) name() string { return e.label }

func (e *fakeEngine) search(_ context.Context, q harness.Query) (answer, time.Duration, error) {
	*e.order = append(*e.order, e.label+" "+q.Name)
	return e.found, 3 * time.Millisecond, nil
}

func TestMeasureLatencyInterleavesAndCountsRounds(t *testing.T) {
	var order []string
	engines := []engine{&fakeEngine{"trawl", &order, answer{1, 1}}, &fakeEngine{"ripgrep", &order, answer{1, 1}}}
	var queries []harness.Query
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		queries = append(queries, harness.Query{Name: name, Group: "g", Pattern: name})
	}
	res := newQueryResults(queries)
	if err := measureLatency(t.Context(), engines, res, 2, 4, 0); err != nil {
		t.Fatal(err)
	}
	perRound := len(engines) * len(queries)
	if len(order) != (2+4)*perRound {
		t.Errorf("%d searches", len(order))
	}
	for _, q := range res {
		for _, e := range engines {
			if n := len(q.Latencies[e.name()]); n != 4 {
				t.Errorf("%s has %d latencies of %s, want 4", q.Name, n, e.name())
			}
		}
	}
	first, second := slices.Clone(order[:perRound]), slices.Clone(order[perRound:2*perRound])
	if slices.Equal(first, second) {
		t.Error("two rounds ran in the same order")
	}
	slices.Sort(first)
	slices.Sort(second)
	if !slices.Equal(first, second) {
		t.Error("two rounds ran different searches")
	}
}

func TestReportSaysWhereTrawlLoses(t *testing.T) {
	group := func(name string, trawl, zoekt, limited, rg float64) groupResult {
		return groupResult{Name: name, Queries: 1, Summary: map[string]harness.Summary{
			"trawl": {P50: trawl}, "zoekt": {P50: zoekt}, "zoekt-limited": {P50: limited}, "ripgrep": {P50: rg},
		}}
	}
	r := &results{
		Setup:    harness.Setup{Commit: strings.Repeat("0", 40)},
		Versions: map[string]string{},
		Options:  map[string]any{},
		Corpus:   &corpusInfo{Name: "test"},
		Engines:  []string{"trawl", "zoekt", "zoekt-limited", "ripgrep"},
		Groups:   []groupResult{group("won", 1, 2, 0.5, 9), group("lost", 3, 2, 1, 9)},
	}
	got := report(r)
	for _, want := range []string{
		"| won | 1 | **1.00** / 0.00 | 2.00 / 0.00 | 0.50 / 0.00 | 9.00 / 0.00 |",
		"| lost | 1 | 3.00 / 0.00 | **2.00** / 0.00 |",
		"Trawl is not the fastest exact search for: lost (Zoekt).",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks %q:\n%s", want, got)
		}
	}
}

func TestReportSaysThatTrawlIsNotLimitedToCores(t *testing.T) {
	const want = "Trawl is limited only by its number of threads"
	for cores, limited := range map[int]bool{15: false, 5: true} {
		got := report(&results{
			Setup:   harness.Setup{Commit: strings.Repeat("0", 40), Cores: 15},
			Options: map[string]any{"cores": cores},
			Corpus:  &corpusInfo{Name: "test"},
		})
		if strings.Contains(got, want) != limited {
			t.Errorf("%d of 15 cores: said %v, want %v:\n%s", cores, !limited, limited, got)
		}
	}
}

// slowEngine takes until the search is given up.
type slowEngine struct{ searches int }

func (e *slowEngine) name() string { return "zoekt" }

func (e *slowEngine) search(ctx context.Context, _ harness.Query) (answer, time.Duration, error) {
	e.searches++
	<-ctx.Done()
	return answer{}, 0, ctx.Err()
}

func TestMeasureLatencyGivesUp(t *testing.T) {
	var order []string
	slow := &slowEngine{}
	res := newQueryResults([]harness.Query{{Name: "a", Group: "g", Pattern: "a"}})
	const limit = 20 * time.Millisecond
	if err := measureLatency(t.Context(), []engine{&fakeEngine{"trawl", &order, answer{1, 1}}, slow}, res, 1, 3, limit); err != nil {
		t.Fatal(err)
	}
	if slow.searches != 1 {
		t.Errorf("tried %d times", slow.searches)
	}
	q := res[0]
	if !slices.Equal(q.GaveUp, []string{"zoekt"}) || !slices.Equal(q.Latencies["zoekt"], []float64{20, 20, 20}) {
		t.Errorf("gave up %q, latencies %v", q.GaveUp, q.Latencies)
	}
	if _, ok := q.Answers["zoekt"]; ok {
		t.Error("has an answer from a search that was given up")
	}
	if len(q.Latencies["trawl"]) != 3 {
		t.Errorf("the other engine was measured %d times", len(q.Latencies["trawl"]))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := measureLatency(ctx, []engine{&slowEngine{}}, newQueryResults([]harness.Query{q.Query}), 0, 1, time.Minute); err == nil {
		t.Error("took an interruption for a slow search")
	}
}

func TestCheckAgreementSkipsWhatWasGivenUp(t *testing.T) {
	q := queryResult{Answers: map[string]answer{"ripgrep": {1, 2}}}
	if err := checkAgreement([]queryResult{q}); err == nil {
		t.Error("accepted a missing answer")
	}
	q.GaveUp = []string{"trawl"}
	if err := checkAgreement([]queryResult{q}); err != nil {
		t.Error(err)
	}
}

// pickyEngine fails for some queries and never answers one.
type pickyEngine struct{ asked []string }

func (e *pickyEngine) name() string { return "trawl" }

func (e *pickyEngine) search(ctx context.Context, q harness.Query) (answer, time.Duration, error) {
	e.asked = append(e.asked, q.Name)
	switch q.Name {
	case "bad", "worse":
		return answer{}, 0, errors.New("incomplete answer")
	case "endless":
		<-ctx.Done()
		return answer{}, 0, ctx.Err()
	}
	return answer{1, 1}, time.Millisecond, nil
}

func TestCheckAnswers(t *testing.T) {
	queries := func(names ...string) (qs []harness.Query) {
		for _, name := range names {
			qs = append(qs, harness.Query{Name: name, Pattern: name})
		}
		return qs
	}
	e := &pickyEngine{}
	err := checkAnswers(t.Context(), e, queries("bad", "good", "worse"), 0)
	if err == nil || !strings.Contains(err.Error(), "2 of 3") || !strings.Contains(err.Error(), "bad") || !strings.Contains(err.Error(), "worse") {
		t.Errorf("want an error that names both queries, got %v", err)
	}
	if len(e.asked) != 3 {
		t.Errorf("stopped after %q", e.asked)
	}
	if err := checkAnswers(t.Context(), &pickyEngine{}, queries("good", "endless"), 20*time.Millisecond); err != nil {
		t.Errorf("a slow search is not a failure: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := checkAnswers(ctx, &pickyEngine{}, queries("endless"), time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("took an interruption for a slow search: %v", err)
	}
}
