package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// Query is one line of queries.jsonl.
type Query struct {
	Name            string `json:"name"`
	Group           string `json:"group"`
	Pattern         string `json:"pattern"`
	Literal         bool   `json:"literal"`
	CaseInsensitive bool   `json:"case_insensitive"`
}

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

// LoadQueries reads a query set and checks that every query is usable.
func LoadQueries(path string) ([]Query, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	queries, err := parseQueries(content)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return queries, nil
}

func parseQueries(content []byte) ([]Query, error) {
	var queries []Query
	names := map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for line := 1; scanner.Scan(); line++ {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var q Query
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&q); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if q.Name == "" || q.Group == "" || q.Pattern == "" {
			return nil, fmt.Errorf("line %d: name, group and pattern must be set", line)
		}
		if names[q.Name] {
			return nil, fmt.Errorf("line %d: a second query named %q", line, q.Name)
		}
		names[q.Name] = true
		if _, err := q.Regexp(); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		queries = append(queries, q)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(queries) == 0 {
		return nil, errors.New("no queries")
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
