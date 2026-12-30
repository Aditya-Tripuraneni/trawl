// Command summary writes the results in docs/results.md from the JSON files of
// the last measurements, so that no number there is typed by hand.
//
//	go run ./bench/summary                           prints them
//	go run ./bench/summary --write docs/results.md   puts them into the page
//
// It needs the results of bench/run.sh and of bench/rollout/run.sh, all from
// the same version of Trawl.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

type options struct {
	corpora   string
	results   string
	write     string
	rehearsal bool
}

func main() {
	var opts options
	flag.StringVar(&opts.corpora, "corpora", "linux", "corpora to show the comparison for, separated by commas")
	flag.StringVar(&opts.results, "results", "", "directory with the results (default bench/results)")
	flag.StringVar(&opts.write, "write", "", "file to put the section into, in place of its RESULTS comment (default: print it)")
	flag.BoolVar(&opts.rehearsal, "rehearsal", false, "accept the results of rehearsals and of different versions, to try this program out")
	flag.Parse()
	harness.Main("summary", func(context.Context) error { return run(opts) })
}

func run(opts options) error {
	if opts.rehearsal && opts.write != "" {
		return errors.New("--rehearsal only prints")
	}
	if opts.results == "" {
		root, err := harness.Root()
		if err != nil {
			return err
		}
		opts.results = filepath.Join(root, "bench", "results")
	}
	var in input
	for corpus := range strings.SplitSeq(opts.corpora, ",") {
		var c comparison
		if err := loadLatest(opts.results, corpus, &c); err != nil {
			return err
		}
		in.comparisons = append(in.comparisons, c)
	}
	if err := errors.Join(loadLatest(opts.results, "tail", &in.tail), loadLatest(opts.results, "rollout", &in.rollout)); err != nil {
		return err
	}
	if !opts.rehearsal {
		if err := in.check(); err != nil {
			return err
		}
	}
	section := in.section()
	if opts.write == "" {
		fmt.Print(section)
		return nil
	}
	old, err := os.ReadFile(opts.write)
	if err != nil {
		return err
	}
	updated, err := replaceSection(string(old), section)
	if err != nil {
		return fmt.Errorf("%s: %w", opts.write, err)
	}
	return os.WriteFile(opts.write, []byte(updated), 0o644)
}

// loadLatest reads the newest DATE-name.json in dir.
func loadLatest(dir, name string, into any) error {
	// The date is spelled out, so that "linux" does not find "linux-ripgrep".
	files, err := filepath.Glob(filepath.Join(dir, "[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-"+name+".json"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no results of %q in %s", name, dir)
	}
	latest := slices.Max(files)
	content, err := os.ReadFile(latest)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, into); err != nil {
		return fmt.Errorf("%s: %w", latest, err)
	}
	return nil
}

const (
	beginMark = "<!-- RESULTS: written by bench/summary; do not edit -->"
	endMark   = "<!-- END OF RESULTS -->"
)

// marked is the section of an earlier run, or the comment that holds its place.
var marked = regexp.MustCompile(`(?s)<!-- RESULTS\b[^>]*-->(.*<!-- END OF RESULTS -->)?`)

func replaceSection(text, section string) (string, error) {
	if n := strings.Count(text, "<!-- RESULTS"); n != 1 {
		return "", fmt.Errorf("want one RESULTS comment, found %d", n)
	}
	at := marked.FindStringIndex(text)
	if at == nil {
		return "", errors.New("the RESULTS comment does not end")
	}
	return text[:at[0]] + beginMark + "\n" + section + endMark + text[at[1]:], nil
}
