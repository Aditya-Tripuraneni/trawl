package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

func TestReplaceSection(t *testing.T) {
	const placeholder = "# T\n\n<!-- RESULTS: filled in later -->\n\n## Next\n"
	first, err := replaceSection(placeholder, "one\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "# T\n\n" + beginMark + "\none\n" + endMark + "\n\n## Next\n"; first != want {
		t.Errorf("got %q", first)
	}
	second, err := replaceSection(first, "two\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(first, "one", "two", 1); second != want {
		t.Errorf("got %q", second)
	}
	for _, bad := range []string{"", placeholder + placeholder, "<!-- RESULTS"} {
		if _, err := replaceSection(bad, "x"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

const (
	compareJSON = `{
		"setup": {"date": "2026-01-02", "commit": "0123456789abcdef", "cpu": "Test CPU", "cores": 8, "ram_bytes": 17179869184},
		"versions": {"ripgrep": "16.0.0", "zoekt": "v0.0.0-20260101000000-abcdefabcdef"},
		"options": {"cores": 8, "reps": 20, "shards": 4, "limit_seconds": 2},
		"corpus": {"repos": [{"name": "linux", "tag": "v1"}, {"name": "go", "tag": "v2"}], "files": 95989, "bytes": 1484240976,
			"trawl": {"build_seconds": 5, "bytes": 1700000000}, "zoekt": {"build_seconds": 60, "bytes": 4000000000}},
		"engines": ["trawl", "zoekt", "zoekt-limited", "ripgrep"],
		"queries": [
			{"group": "rare-literal", "pattern": "kmalloc", "summary": {"trawl": {"p50_ms": 1}, "zoekt": {"p50_ms": 18}, "zoekt-limited": {"p50_ms": 0.5}, "ripgrep": {"p50_ms": 1234}}},
			{"group": "no-trigram", "pattern": "a|b", "summary": {"trawl": {"p50_ms": 40}, "zoekt": {"p50_ms": 20}, "zoekt-limited": {"p50_ms": 5}, "ripgrep": {"p50_ms": 300}}}],
		"notes": ["One note.", "Another."],
		"groups": [
			{"name": "rare-literal", "summary": {"trawl": {"p50_ms": 1, "p99_ms": 2}, "zoekt": {"p50_ms": 3, "p99_ms": 4},
				"zoekt-limited": {"p50_ms": 0.5, "p99_ms": 2000}, "ripgrep": {"p50_ms": 1234, "p99_ms": 2000}}},
			{"name": "no-trigram", "summary": {"trawl": {"p50_ms": 50, "p99_ms": 60}, "zoekt": {"p50_ms": 20, "p99_ms": 30},
				"zoekt-limited": {"p50_ms": 5, "p99_ms": 6}, "ripgrep": {"p50_ms": 300, "p99_ms": 400}}}]}`
	tailJSON = `{
		"setup": {"commit": "0123456789abcdef"},
		"options": {"shards": 8, "replicas": 2, "qps": 100, "delay_ms": 200, "delay_fraction": 0.05},
		"results": [
			{"one_replica_slow": true, "backup_requests": false, "latency_ms": {"p50": 1, "p99": 203, "p99_9": 210}},
			{"one_replica_slow": true, "backup_requests": false, "latency_ms": {"p50": 3, "p99": 201, "p99_9": 250}},
			{"one_replica_slow": true, "backup_requests": false, "latency_ms": {"p50": 2, "p99": 202, "p99_9": 230}},
			{"one_replica_slow": true, "backup_requests": true, "latency_ms": {"p50": 1, "p99": 9, "p99_9": 40}, "extra_requests_fraction": 0.056}]}`
	rolloutJSON = `{"setup": {"commit": "0123456789abcdef"}, "steps": [
		{"step": "restart", "sent": 1000}, {"step": "index-update", "sent": 520, "failed": 1, "incomplete": 2, "mixed": 4, "wrong": 3},
		{"step": "index-back", "sent": 10}, {"step": "two-index-updates", "sent": 20}]}`
)

func results(t *testing.T, compare, tail, rollout string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"2026-01-01-linux.json": "an older one", "2026-01-02-linux.json": compare, "2026-01-02-linux-ripgrep.json": "another set",
		"2026-01-02-tail.json": tail, "2026-01-02-rollout.json": rollout,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSection(t *testing.T) {
	dir := results(t, compareJSON, tailJSON, rolloutJSON)
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("<!-- RESULTS -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(options{corpora: "linux", results: dir, write: readme}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"linux v1 and go v2 (95,989 files, 1.48 GB)",
		// The geometric mean of 18 and 0.5 is 3.
		"Over all queries the median is 20.5 ms for Trawl, 19.0 ms for Zoekt, 2.75 ms for Zoekt, stopping early, and 767 ms for ripgrep. " +
			"Where both count every match, Trawl is faster than Zoekt on 1 of 2, and 3.0 times as fast in the geometric mean. " +
			"Zoekt, stopping early, is faster than Trawl on 2.",
		"One note. Another.",
		"| rare literal | `kmalloc` | **1.00** / 2.00 | 3.00 / 4.00 | 0.50 / > 2,000 | 1,234 / 2,000 |",
		"| no trigram | `a\\|b` | 50.0 / 60.0 | **20.0** / 30.0 |",
		"Trawl is not the fastest for: no trigram.",
		"| yes | no | 2.00 | 202 | 230 | 0.0% |",
		"| yes | yes | 1.00 | 9.00 | 40.0 | 5.6% |",
		"restarted every server, switched to a new index, went back to the previous index and switched to a new index twice in a row, " +
			"1,550 searches were sent: 1 failed, 2 were incomplete, and 3 were wrong. " +
			"4 combined two versions of the index, and said so.",
	} {
		if !strings.Contains(string(content), want) {
			t.Errorf("no %q in\n%s", want, content)
		}
	}
}

func TestRefusesUnfitResults(t *testing.T) {
	change := func(text, old, replacement string) string {
		changed := strings.Replace(text, old, replacement, 1)
		if changed == text || !json.Valid([]byte(changed)) {
			t.Fatalf("cannot replace %q", old)
		}
		return changed
	}
	for name, dir := range map[string]string{
		"rehearsal":       results(t, change(compareJSON, `"cores": 8, "reps"`, `"rehearsal": true, "reps"`), tailJSON, rolloutJSON),
		"other version":   results(t, compareJSON, change(tailJSON, "0123", "3210"), rolloutJSON),
		"changed version": results(t, compareJSON, tailJSON, change(rolloutJSON, `"setup": {`, `"setup": {"modified": true, `)),
	} {
		if err := run(options{corpora: "linux", results: dir}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := run(options{corpora: "mix", results: results(t, compareJSON, tailJSON, rolloutJSON)}); err == nil {
		t.Error("accepted a corpus without results")
	}
}

func TestManyRepositoriesAreNotListed(t *testing.T) {
	var c comparison
	for i := range 9 {
		c.Corpus.Repos = append(c.Corpus.Repos, harness.Repo{Name: string(rune('a' + i)), Tag: "v1"})
	}
	if got, want := c.repos(), "[9 repositories](bench/corpora.tsv)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
