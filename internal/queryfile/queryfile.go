// Package queryfile reads files with one JSON query per line, such as
// bench/queries.jsonl.
package queryfile

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Query is one line of the file.
type Query struct {
	Name            string `json:"name"`
	Group           string `json:"group"`
	Pattern         string `json:"pattern"`
	Literal         bool   `json:"literal"`
	CaseInsensitive bool   `json:"case_insensitive"`
}

// Load reads the file at path.
func Load(path string) ([]Query, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	queries, err := Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return queries, nil
}

// Read is strict: a misspelled field would otherwise quietly measure
// something else than intended.
func Read(r io.Reader) ([]Query, error) {
	var queries []Query
	lines := bufio.NewScanner(r)
	for n := 1; lines.Scan(); n++ {
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		d := json.NewDecoder(strings.NewReader(lines.Text()))
		d.DisallowUnknownFields()
		var q Query
		if err := d.Decode(&q); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if d.More() {
			return nil, fmt.Errorf("line %d: more than one query", n)
		}
		if q.Name == "" || q.Group == "" || q.Pattern == "" {
			return nil, fmt.Errorf("line %d: name, group and pattern are required", n)
		}
		queries = append(queries, q)
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(queries) == 0 {
		return nil, errors.New("no queries")
	}
	return queries, nil
}
