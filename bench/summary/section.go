package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

// These are the parts of the JSON files that the section shows.

type comparison struct {
	Setup    harness.Setup     `json:"setup"`
	Versions map[string]string `json:"versions"`
	Options  struct {
		Cores     int     `json:"cores"`
		Reps      int     `json:"reps"`
		Shards    int     `json:"shards"`
		Rehearsal bool    `json:"rehearsal"`
		Limit     float64 `json:"limit_seconds"`
	} `json:"options"`
	Corpus struct {
		Repos []harness.Repo `json:"repos"`
		Files int            `json:"files"`
		Bytes int64          `json:"bytes"`
		Trawl index          `json:"trawl"`
		Zoekt index          `json:"zoekt"`
	} `json:"corpus"`
	Engines []string `json:"engines"`
	Queries []struct {
		harness.Query
		Summary map[string]harness.Summary `json:"summary"`
	} `json:"queries"`
	Groups []struct {
		Name    string                     `json:"name"`
		Summary map[string]harness.Summary `json:"summary"`
	} `json:"groups"`
	Notes []string `json:"notes"`
}

type index struct {
	BuildSeconds float64 `json:"build_seconds"`
	Bytes        int64   `json:"bytes"`
}

type tail struct {
	Setup   harness.Setup `json:"setup"`
	Options struct {
		Shards        int     `json:"shards"`
		Replicas      int     `json:"replicas"`
		QPS           float64 `json:"qps"`
		DelayMS       int     `json:"delay_ms"`
		DelayFraction float64 `json:"delay_fraction"`
		Rehearsal     bool    `json:"rehearsal"`
	} `json:"options"`
	Results []tailRun `json:"results"`
}

type tailRun struct {
	Slow    bool `json:"one_replica_slow"`
	Backups bool `json:"backup_requests"`
	Latency struct {
		P50  float64 `json:"p50"`
		P99  float64 `json:"p99"`
		P999 float64 `json:"p99_9"`
	} `json:"latency_ms"`
	Extra float64 `json:"extra_requests_fraction"`
}

type rollout struct {
	Setup harness.Setup `json:"setup"`
	Steps []struct {
		Step       string `json:"step"`
		Sent       int    `json:"sent"`
		Failed     int    `json:"failed"`
		Incomplete int    `json:"incomplete"`
		Mixed      int    `json:"mixed"`
		Wrong      int    `json:"wrong"`
	} `json:"steps"`
}

type input struct {
	comparisons []comparison
	tail        tail
	rollout     rollout
}

// check refuses results that must not be shown together, or at all.
func (in *input) check() error {
	setups := []harness.Setup{in.tail.Setup, in.rollout.Setup}
	rehearsal := in.tail.Options.Rehearsal
	for _, c := range in.comparisons {
		setups = append(setups, c.Setup)
		rehearsal = rehearsal || c.Options.Rehearsal
	}
	if rehearsal {
		return errors.New("the latest results are from a rehearsal")
	}
	for _, s := range setups {
		if s.Commit != setups[0].Commit {
			return fmt.Errorf("the latest results are from different versions, %.12s and %.12s", setups[0].Commit, s.Commit)
		}
		if s.Modified {
			return fmt.Errorf("the results of %s are from a version with uncommitted changes", s.Date)
		}
	}
	return nil
}

func (in *input) section() string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	p("## Results\n\n")
	for _, c := range in.comparisons {
		c.write(p)
	}
	in.tail.write(p)
	in.rollout.write(p)
	p("[`bench/README.md`](bench/README.md) says how all this is measured, and what it does not show.\n")
	return b.String()
}

type printer func(format string, args ...any)

var titles = map[string]string{"trawl": "Trawl", "zoekt": "Zoekt", "zoekt-limited": "Zoekt, stopping early", "ripgrep": "ripgrep"}

func (c *comparison) write(p printer) {
	p("Searching %s (%s files, %.2f GB) on an %s with %d cores and %d GB of memory, with Trawl %.12s in %d shards, Zoekt %s and ripgrep %s, "+
		"one search at a time, %d runs of each of %d queries:\n\n",
		c.repos(), thousands(c.Corpus.Files), float64(c.Corpus.Bytes)/1e9, c.Setup.CPU, c.Options.Cores, c.Setup.RAMBytes>>30,
		c.Setup.Commit, c.Options.Shards, zoektCommit(c.Versions["zoekt"]), c.Versions["ripgrep"], c.Options.Reps, len(c.Queries))

	p("| Queries | For example |")
	for _, e := range c.Engines {
		p(" %s |", titles[e])
	}
	p("\n|---|---|%s\n", strings.Repeat("--:|", len(c.Engines)))
	var lost []string
	for _, g := range c.Groups {
		for _, q := range c.Queries {
			if q.Group == g.Name {
				p("| %s | `%s` |", strings.ReplaceAll(g.Name, "-", " "), strings.ReplaceAll(q.Pattern, "|", `\|`))
				break
			}
		}
		best := ""
		for _, e := range c.Engines {
			if e != "zoekt-limited" && (best == "" || g.Summary[e].P50 < g.Summary[best].P50) {
				best = e
			}
		}
		if best != "trawl" {
			lost = append(lost, strings.ReplaceAll(g.Name, "-", " "))
		}
		for _, e := range c.Engines {
			format := " %s / %s |"
			if e == best {
				format = " **%s** / %s |"
			}
			p(format, c.ms(e, g.Summary[e].P50), c.ms(e, g.Summary[e].P99))
		}
		p("\n")
	}
	p("\nMilliseconds, median / 99th percentile. The lowest median among the tools that count every match is bold; " +
		"Zoekt normally stops when it has enough.")
	if len(lost) > 0 {
		p(" Trawl is not the fastest for: %s.", strings.Join(lost, ", "))
	}
	p("\n\n")
	c.writeOverall(p)
	t, z := c.Corpus.Trawl, c.Corpus.Zoekt
	p("Trawl's index takes %.2f GB and was built in %.1f s, Zoekt's %.2f GB and %.1f s; both contain the text. ripgrep has none and reads every file.",
		float64(t.Bytes)/1e9, t.BuildSeconds, float64(z.Bytes)/1e9, z.BuildSeconds)
	for _, note := range c.Notes {
		p(" %s", note)
	}
	p("\n\n")
}

// repos names what was searched, unless that would be a long list.
func (c *comparison) repos() string {
	if n := len(c.Corpus.Repos); n > 8 {
		return fmt.Sprintf("[%d repositories](bench/corpora.tsv)", n)
	}
	var repos []string
	for _, r := range c.Corpus.Repos {
		repos = append(repos, r.Name+" "+r.Tag)
	}
	return join(repos)
}

// writeOverall compares each query's median, so that every query counts the same,
// whichever group it is in and however long it takes.
func (c *comparison) writeOverall(p printer) {
	var medians []string
	for _, e := range c.Engines {
		var values []float64
		for _, q := range c.Queries {
			values = append(values, q.Summary[e].P50)
		}
		medians = append(medians, c.ms(e, median(values))+" ms for "+titles[e])
	}
	faster, earlyFaster, logs := 0, 0, 0.0
	for _, q := range c.Queries {
		trawl, zoekt := q.Summary["trawl"].P50, q.Summary["zoekt"].P50
		logs += math.Log(zoekt / trawl)
		if trawl < zoekt {
			faster++
		}
		if q.Summary["zoekt-limited"].P50 < trawl {
			earlyFaster++
		}
	}
	last := len(medians) - 1
	p("Over all queries the median is %s, and %s. Where both count every match, Trawl is faster than Zoekt on %d of %d, and %.1f times as fast in the "+
		"geometric mean. Zoekt, stopping early, is faster than Trawl on %d.\n\n",
		strings.Join(medians[:last], ", "), medians[last], faster, len(c.Queries), math.Exp(logs/float64(len(c.Queries))), earlyFaster)
}

// ms formats a latency. One that equals the limit is that of a search that was
// given up, except for ripgrep, which has no limit.
func (c *comparison) ms(engine string, v float64) string {
	if limit := 1000 * c.Options.Limit; limit > 0 && v >= limit && engine != "ripgrep" {
		return "> " + milliseconds(limit)
	}
	return milliseconds(v)
}

func (t *tail) write(p printer) {
	o := t.Options
	p("One of the %d replicas of a shard holds up %g%% of its searches for %d ms (%d shards, %g searches per second):\n\n",
		o.Replicas, 100*o.DelayFraction, o.DelayMS, o.Shards, o.QPS)
	p("| Slow replica | Backup requests | Median | 99%% | 99.9%% | Extra requests |\n|---|---|--:|--:|--:|--:|\n")
	rounds := 0
	for _, slow := range []bool{false, true} {
		for _, backups := range []bool{false, true} {
			var runs []tailRun
			for _, r := range t.Results {
				if r.Slow == slow && r.Backups == backups {
					runs = append(runs, r)
				}
			}
			rounds = len(runs)
			if rounds == 0 {
				continue
			}
			of := func(value func(tailRun) float64) float64 {
				var values []float64
				for _, r := range runs {
					values = append(values, value(r))
				}
				return median(values)
			}
			p("| %s | %s | %s | %s | %s | %.1f%% |\n", yes(slow), yes(backups),
				milliseconds(of(func(r tailRun) float64 { return r.Latency.P50 })),
				milliseconds(of(func(r tailRun) float64 { return r.Latency.P99 })),
				milliseconds(of(func(r tailRun) float64 { return r.Latency.P999 })),
				100*of(func(r tailRun) float64 { return r.Extra }))
		}
	}
	p("\nMilliseconds from when each search was due")
	if rounds > 1 {
		p("; each number is the median of %d runs", rounds)
	}
	p(".\n\n")
}

func (r *rollout) write(p printer) {
	titles := map[string]string{
		"restart": "restarted every server", "evictions": "evicted them all (as draining a node does)", "index-update": "switched to a new index",
		"index-back": "went back to the previous index", "two-index-updates": "switched to a new index twice in a row",
	}
	var steps []string
	var sent, failed, incomplete, mixed, wrong int
	for _, s := range r.Steps {
		title, ok := titles[s.Step]
		if !ok {
			title = s.Step
		}
		steps = append(steps, title)
		sent, failed, incomplete, mixed, wrong = sent+s.Sent, failed+s.Failed, incomplete+s.Incomplete, mixed+s.Mixed, wrong+s.Wrong
	}
	p("While a Kubernetes cluster %s, %s searches were sent: %d failed, %d were incomplete, and %d were wrong. "+
		"%d combined two versions of the index, and said so.\n\n",
		join(steps), thousands(sent), failed, incomplete, wrong, mixed)
}

func median(values []float64) float64 {
	slices.Sort(values)
	middle := len(values) / 2
	if len(values)%2 == 1 {
		return values[middle]
	}
	return (values[middle-1] + values[middle]) / 2
}

func milliseconds(v float64) string {
	switch {
	case v < 10:
		return fmt.Sprintf("%.2f", v)
	case v < 100:
		return fmt.Sprintf("%.1f", v)
	}
	return thousands(int(v + 0.5))
}

// thousands writes 1234567 as 1,234,567.
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func join(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	last := len(items) - 1
	return strings.Join(items[:last], ", ") + " and " + items[last]
}

func yes(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// zoektCommit shortens v0.0.0-20261221125438-5405482efa87. Zoekt has no
// releases, so the commit is all that says which version it is.
func zoektCommit(version string) string { return version[strings.LastIndexByte(version, '-')+1:] }
