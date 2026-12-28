package harness

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/queryfile"
)

// Query is one line of a query file.
type Query queryfile.Query

// API returns q as the query server takes it.
func (q Query) API(maxFiles, maxLines int) api.Query {
	return api.Query{
		Pattern: q.Pattern, Literal: q.Literal, CaseInsensitive: q.CaseInsensitive,
		MaxFiles: maxFiles, MaxLines: maxLines,
	}
}

// Regexp compiles q with Go's engine, which has the same syntax as RE2.
func (q Query) Regexp() (*regexp.Regexp, error) {
	pattern := q.Pattern
	if q.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if q.CaseInsensitive {
		pattern = "(?i)" + pattern
	}
	return regexp.Compile(pattern)
}

// LoadQueries reads a query file and checks that every query is usable.
func LoadQueries(path string) ([]Query, error) {
	loaded, err := queryfile.Load(path)
	if err != nil {
		return nil, err
	}
	queries, err := checkQueries(loaded)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return queries, nil
}

func checkQueries(loaded []queryfile.Query) ([]Query, error) {
	var queries []Query
	names := map[string]bool{}
	for _, l := range loaded {
		q := Query(l)
		if names[q.Name] {
			return nil, fmt.Errorf("a second query named %q", q.Name)
		}
		names[q.Name] = true
		if _, err := q.Regexp(); err != nil {
			return nil, fmt.Errorf("query %s: %w", q.Name, err)
		}
		queries = append(queries, q)
	}
	return queries, nil
}

// Groups lists the groups of queries in order of appearance.
func Groups(queries []Query) []string {
	var groups []string
	for _, q := range queries {
		if !slices.Contains(groups, q.Group) {
			groups = append(groups, q.Group)
		}
	}
	return groups
}
