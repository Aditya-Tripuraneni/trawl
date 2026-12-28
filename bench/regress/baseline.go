package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

// tolerance is how much a count may grow, as a fraction.
const tolerance = 0.02

type counts map[string]uint64

// exact are the counts that describe the input and the answers. A change of
// these is not a matter of better or worse, but an error in one of the versions.
var exact = map[string]bool{"files": true, "content_bytes": true, "files_matched": true, "lines_matched": true}

type baseline struct {
	Corpus  []harness.Repo    `json:"corpus"`
	Index   counts            `json:"index"`
	Queries map[string]counts `json:"queries"`
}

// encode writes one query per line, for readable diffs.
func (b *baseline) encode() ([]byte, error) {
	var out bytes.Buffer
	line := func(format string, v any) error {
		content, err := json.Marshal(v)
		fmt.Fprintf(&out, format, content)
		return err
	}
	if err := line("{\n\"corpus\": %s,\n", b.Corpus); err != nil {
		return nil, err
	}
	if err := line("\"index\": %s,\n\"queries\": {", b.Index); err != nil {
		return nil, err
	}
	separator := "\n"
	for _, name := range slices.Sorted(maps.Keys(b.Queries)) {
		if err := line(fmt.Sprintf("%s  %q: %%s", separator, name), b.Queries[name]); err != nil {
			return nil, err
		}
		separator = ",\n"
	}
	out.WriteString("\n}\n}\n")
	return out.Bytes(), nil
}

// compare lists what got does worse than want, and what it does better.
func compare(want, got *baseline) (worse, better []string) {
	if !slices.Equal(want.Corpus, got.Corpus) {
		return []string{fmt.Sprintf("the baseline is of another corpus: %+v", want.Corpus)}, nil
	}
	check := func(what string, want, got counts) {
		names := slices.Sorted(maps.Keys(got))
		for name := range want {
			if _, ok := got[name]; !ok {
				worse = append(worse, fmt.Sprintf("%s: %s is no longer counted", what, name))
			}
		}
		for _, name := range names {
			before, known := want[name]
			now := got[name]
			line := fmt.Sprintf("%s: %s was %d, is %d", what, name, before, now)
			if before > 0 {
				line += fmt.Sprintf(" (%+.1f%%)", 100*(float64(now)/float64(before)-1))
			}
			switch {
			case !known:
				worse = append(worse, fmt.Sprintf("%s: %s is not in the baseline", what, name))
			case exact[name] && now != before:
				worse = append(worse, line+", but must not change")
			case float64(now) > float64(before)*(1+tolerance):
				worse = append(worse, line)
			case float64(now) < float64(before)*(1-tolerance):
				better = append(better, line)
			}
		}
	}
	check("index", want.Index, got.Index)
	for _, name := range slices.Sorted(maps.Keys(got.Queries)) {
		if _, ok := want.Queries[name]; !ok {
			worse = append(worse, fmt.Sprintf("query %s is not in the baseline", name))
			continue
		}
		check("query "+name, want.Queries[name], got.Queries[name])
	}
	for name := range want.Queries {
		if _, ok := got.Queries[name]; !ok {
			worse = append(worse, fmt.Sprintf("query %s is no longer run", name))
		}
	}
	return worse, better
}
