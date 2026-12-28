package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MaxFileBytes is the size limit for indexed files in every benchmark. It is
// trawl-ingest's default.
const MaxFileBytes = 8 << 20

// Repo is a repository of a corpus, a line of corpora.tsv.
type Repo struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Tag    string `json:"tag"`
	Commit string `json:"commit"`
}

// LoadCorpus returns the repositories of a corpus as listed in bench/corpora.tsv
// below root.
func LoadCorpus(root, corpus string) ([]Repo, error) {
	list := filepath.Join(root, "bench", "corpora.tsv")
	content, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	var repos []Repo
	for line := range strings.Lines(string(content)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("%s: want 5 fields: %q", list, line)
		}
		if slices.Contains(strings.Split(f[4], ","), corpus) {
			repos = append(repos, Repo{Name: f[0], URL: f[1], Tag: f[2], Commit: f[3]})
		}
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("%s has no corpus %q", list, corpus)
	}
	return repos, nil
}

// IngestArgs returns the flags that make trawl-ingest read repos from where
// fetch.sh put them.
func IngestArgs(root string, repos []Repo) []string {
	args := []string{"--max-file-bytes", fmt.Sprint(MaxFileBytes)}
	for _, r := range repos {
		clone := filepath.Join(root, "data", "src", r.Name+".git")
		args = append(args, "--repo", fmt.Sprintf("%s=%s@%s", r.Name, clone, r.Commit))
	}
	return args
}

// DataDir is where benchmarks keep indexes. macOS does not index directories
// with this ending for Spotlight, which would disturb a measurement.
func DataDir(root string) string { return filepath.Join(root, "data", "bench.noindex") }
