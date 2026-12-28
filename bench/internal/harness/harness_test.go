package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func TestSummarize(t *testing.T) {
	var latencies []time.Duration
	for i := range 1000 {
		latencies = append(latencies, time.Duration(1000-i)*time.Millisecond) // 1000 ms down to 1 ms
	}
	got := Summarize(latencies)
	want := Summary{Count: 1000, Mean: 500.5, P50: 500, P90: 900, P99: 990, P999: 999, Max: 1000}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if latencies[0] != time.Second {
		t.Error("the input was reordered")
	}
	if got := Summarize([]time.Duration{time.Second}); got.P50 != 1000 || got.P999 != 1000 {
		t.Errorf("one latency: got %+v", got)
	}
	if got := Summarize(nil); got != (Summary{}) {
		t.Errorf("no latencies: got %+v", got)
	}
}

func TestParseQueriesRejects(t *testing.T) {
	const good = `{"name":"a","group":"g","pattern":"x"}`
	for name, content := range map[string]string{
		"empty file":     "\n",
		"unknown field":  `{"name":"a","group":"g","pattern":"x","ignore_case":true}`,
		"no pattern":     `{"name":"a","group":"g"}`,
		"duplicate name": good + "\n" + good,
		"bad pattern":    `{"name":"a","group":"g","pattern":"("}`,
		"bad JSON":       `{"name":`,
	} {
		if got, err := parseQueries([]byte(content)); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
	if _, err := parseQueries([]byte(`{"name":"a","group":"g","pattern":"(","literal":true}`)); err != nil {
		t.Errorf("a literal that is not a valid pattern: %v", err)
	}
}

// The published query set must load, and every query must avoid syntax that
// the compared tools read differently.
func TestQuerySet(t *testing.T) {
	queries, err := LoadQueries("../../queries.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) < 60 || len(Groups(queries)) != 9 {
		t.Errorf("%d queries in groups %q", len(queries), Groups(queries))
	}
	for _, q := range queries {
		if q.Literal {
			continue
		}
		// Unicode in ripgrep, ASCII in RE2; and \s differs in \v.
		for _, class := range []string{`\w`, `\W`, `\d`, `\D`, `\s`, `\S`, `\b`, `\B`} {
			if strings.Contains(q.Pattern, class) {
				t.Errorf("%s uses %s, which does not mean the same in every tool", q.Name, class)
			}
		}
	}
}

func TestRipgrepQuerySet(t *testing.T) {
	queries, err := LoadQueries("../../queries-ripgrep.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 10 {
		t.Errorf("%d queries, not the suite's 10 different ones", len(queries))
	}
}

func TestCheckInfo(t *testing.T) {
	good := api.InfoResponse{Shards: 2, Generations: []string{"new"}}
	if err := checkInfo(good, "new", 2); err != nil {
		t.Error(err)
	}
	for name, info := range map[string]api.InfoResponse{
		"other index":   {Shards: 2, Generations: []string{"old"}},
		"mixed indexes": {Shards: 2, Generations: []string{"new", "old"}},
		"none":          {Shards: 2},
		"shard missing": {Shards: 1, Generations: []string{"new"}},
		"no answer":     {Shards: 2, Generations: []string{"new"}, Incomplete: true},
	} {
		if err := checkInfo(info, "new", 2); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProcess(t *testing.T) {
	dir := t.TempDir()
	p, err := StartProcess(dir, "sleeper", nil, "sleep", "60")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(5 * time.Second); err != nil {
		t.Error(err)
	}
	select {
	case <-p.Exited():
	default:
		t.Error("still running after Stop")
	}

	// A process that ignores SIGTERM is killed.
	p, err = StartProcess(dir, "stubborn", nil, "sh", "-c", `trap "" TERM; echo started; while :; do sleep 0.05; done`)
	if err != nil {
		t.Fatal(err)
	}
	err = p.waitReady(t.Context(), 5*time.Second, func(context.Context) error {
		log, err := os.ReadFile(filepath.Join(dir, "stubborn.log"))
		if err == nil && len(log) == 0 {
			err = errors.New("no output yet")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(100 * time.Millisecond); err == nil {
		t.Error("Stop did not report that it had to kill the process")
	}
}

func TestWaitReadyReportsTheLog(t *testing.T) {
	p, err := StartProcess(t.TempDir(), "broken", nil, "sh", "-c", "echo cannot open the index; exit 1")
	if err != nil {
		t.Fatal(err)
	}
	err = p.waitReady(t.Context(), 5*time.Second, func(context.Context) error { return errors.New("not yet") })
	if err == nil || !strings.Contains(err.Error(), "cannot open the index") {
		t.Errorf("the error does not say why: %v", err)
	}
}

func TestFreeAddressesDiffer(t *testing.T) {
	addrs, err := freeAddresses(20)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range addrs {
		if seen[a] {
			t.Errorf("%s was returned twice", a)
		}
		seen[a] = true
	}
}

func TestLoadCorpus(t *testing.T) {
	const root = "../../.."
	linux, err := LoadCorpus(root, "linux")
	if err != nil || len(linux) != 1 || linux[0].Name != "linux" || len(linux[0].Commit) != 40 {
		t.Errorf("linux: %+v, %v", linux, err)
	}
	if mix, err := LoadCorpus(root, "mix"); err != nil || len(mix) < 5 {
		t.Errorf("mix: %+v, %v", mix, err)
	}
	if _, err := LoadCorpus(root, "lin"); err == nil {
		t.Error("part of a corpus name was accepted")
	}
}

func TestMetrics(t *testing.T) {
	m, err := parseMetrics(`# HELP requests_total Requests.
# TYPE requests_total counter
requests_total{replica="a:1",shard="0"} 3
requests_total{replica="b:1",shard="0"} 4
requests_total{replica="a:1",shard="10"} 5
requests_total_other 100
temperature -1.5e+01
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		want   float64
		name   string
		labels []string
	}{
		{12, "requests_total", nil},
		{7, "requests_total", []string{`shard="0"`}},
		{3, "requests_total", []string{`shard="0"`, `replica="a:1"`}},
		{0, "requests_total", []string{`shard="1"`}},
		{-15, "temperature", nil},
		{0, "absent", nil},
	} {
		if got := m.Sum(test.name, test.labels...); got != test.want {
			t.Errorf("%s%v is %v, want %v", test.name, test.labels, got, test.want)
		}
	}
	if _, err := parseMetrics("<html>"); err == nil {
		t.Error("a page that is not metrics was accepted")
	}
}
