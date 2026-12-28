// Command rollout checks that nobody searching notices an update. run.sh runs
// it in a Kubernetes cluster while it replaces the servers, and then the index.
//
//	rollout truth GENERATION=DIR...   scans exported files for the right answers
//	rollout check                     sends searches and compares the answers
//	rollout report STEP=OUTPUT...     sums up the outputs of check as JSON
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func main() {
	harness.Main("rollout", func(ctx context.Context) error {
		if len(os.Args) > 1 {
			switch args := os.Args[2:]; os.Args[1] {
			case "truth":
				return writeTruth(args)
			case "check":
				return check(ctx, args)
			case "report":
				return writeReport(args)
			}
		}
		return errors.New("usage: rollout truth|check|report [options]; see run.sh")
	})
}

func writeTruth(args []string) error {
	flags := flag.NewFlagSet("truth", flag.ExitOnError)
	shards := flags.Int("shards", 2, "shards of the index")
	flags.Parse(args)
	if flags.NArg() == 0 || *shards < 1 {
		return errors.New("usage: rollout truth [--shards N] GENERATION=DIR...")
	}
	t := truth{Queries: queries(), Generations: map[string][][]totals{}}
	for _, arg := range flags.Args() {
		generation, dir, ok := strings.Cut(arg, "=")
		if !ok {
			return fmt.Errorf("%q is not GENERATION=DIR", arg)
		}
		if err := t.scanTree(generation, dir, *shards); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(t)
}

type tally struct {
	mu       sync.Mutex
	examples []string
	counts
}

type counts struct {
	Sent       int            `json:"sent"`
	Failed     int            `json:"failed"`
	Incomplete int            `json:"incomplete"`
	Mixed      int            `json:"mixed"` // from several generations, and said so
	Wrong      int            `json:"wrong"`
	AnsweredBy map[string]int `json:"answered_by"` // by generations
}

func check(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("check", flag.ExitOnError)
	url := flags.String("url", "http://trawl-server", "the query server")
	truthFile := flags.String("truth", "", "output of rollout truth")
	qps := flags.Float64("qps", 50, "searches to send per second")
	duration := flags.Duration("duration", 2*time.Minute, "how long to send them")
	first := flags.String("first", "", "the generation that must answer at the start")
	last := flags.String("last", "", "the generation that must answer at the end")
	allowMixed := flags.Bool("allow-mixed", harness.AllowMixed, "accept answers from several generations if they say so")
	flags.Parse(args)

	content, err := os.ReadFile(*truthFile)
	if err != nil {
		return err
	}
	var t truth
	if err := json.Unmarshal(content, &t); err != nil {
		return fmt.Errorf("%s: %w", *truthFile, err)
	}
	client, err := api.NewClient(*url, http.DefaultClient)
	if err != nil {
		return err
	}
	result := &tally{counts: counts{AnsweredBy: map[string]int{}}}
	if err := t.onlyFrom(ctx, client, result, *first); err != nil {
		return fmt.Errorf("at the start: %w", err)
	}
	fmt.Println("sending")

	var searches sync.WaitGroup
	begin := time.Now()
	for i := 0; ; i++ {
		// On a fixed schedule, so that a slow answer does not reduce the load.
		due := begin.Add(time.Duration(float64(i) / *qps * float64(time.Second)))
		if due.Sub(begin) >= *duration {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(due)):
		}
		searches.Go(func() { t.search(ctx, client, result, i%len(t.Queries)) })
	}
	searches.Wait()
	err = t.onlyFrom(ctx, client, result, *last)

	fmt.Printf("%d searches in %v: %d failed, %d incomplete, %d wrong, %d mixed and said so\n", result.Sent,
		time.Since(begin).Round(time.Second), result.Failed, result.Incomplete, result.Wrong, result.Mixed)
	for _, g := range slices.Sorted(maps.Keys(result.AnsweredBy)) {
		fmt.Printf("%7d answered from generation %s\n", result.AnsweredBy[g], g)
	}
	for _, e := range result.examples {
		fmt.Println("  ", e)
	}
	// For writeReport, which finds it as the only line that begins with "{".
	summary, jsonErr := json.Marshal(result.counts)
	if jsonErr != nil {
		return jsonErr
	}
	fmt.Println(string(summary))
	if err != nil {
		return fmt.Errorf("at the end: %w", err)
	}
	bad := result.Failed + result.Incomplete + result.Wrong
	if !*allowMixed {
		bad += result.Mixed
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d searches went wrong", bad, result.Sent)
	}
	return nil
}

type stepResult struct {
	Step string `json:"step"`
	counts
}

// writeReport writes the counts of all steps, and what they were measured on.
func writeReport(args []string) error {
	root, err := harness.Root()
	if err != nil {
		return err
	}
	report := struct {
		Setup harness.Setup `json:"setup"`
		Steps []stepResult  `json:"steps"`
	}{}
	if report.Setup, err = harness.DescribeSetup(root); err != nil {
		return err
	}
	for _, arg := range args {
		name, path, ok := strings.Cut(arg, "=")
		if !ok {
			return fmt.Errorf("%q is not STEP=OUTPUT", arg)
		}
		output, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		step := stepResult{Step: name}
		if step.counts, err = parseCounts(string(output)); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		report.Steps = append(report.Steps, step)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(report)
}

// parseCounts finds the counts in the output of check.
func parseCounts(output string) (counts, error) {
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "{") {
			var c counts
			err := json.Unmarshal([]byte(line), &c)
			return c, err
		}
	}
	return counts{}, errors.New("no counts; the searches did not run to the end")
}

// onlyFrom sends every query once and expects answers from one generation.
func (t *truth) onlyFrom(ctx context.Context, client *api.Client, result *tally, generation string) error {
	for i, q := range t.Queries {
		if got := t.search(ctx, client, result, i); got != generation {
			return fmt.Errorf("query %q was answered from generation %q, not %q", q.Name, got, generation)
		}
	}
	return nil
}

// search sends one search, judges the answer, and returns the generations it
// names.
func (t *truth) search(ctx context.Context, client *api.Client, result *tally, query int) string {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sent := time.Now()
	resp, err := client.Search(ctx, t.Queries[query].API(5, 1))

	result.mu.Lock()
	defer result.mu.Unlock()
	result.Sent++
	bad := func(count *int, format string, args ...any) {
		*count++
		if len(result.examples) < 10 {
			result.examples = append(result.examples, fmt.Sprintf("%s query %q: ", sent.UTC().Format("15:04:05.000"),
				t.Queries[query].Name)+fmt.Sprintf(format, args...))
		}
	}
	if err != nil {
		bad(&result.Failed, "%v", err)
		return ""
	}
	generations := strings.Join(resp.Generations, " and ")
	result.AnsweredBy[generations]++
	switch o, why := t.judge(query, resp); o {
	case incomplete:
		bad(&result.Incomplete, "incomplete: %s", why)
	case wrong:
		bad(&result.Wrong, "%s", why)
	case mixed:
		bad(&result.Mixed, "mixed: %s", why)
	}
	return generations
}
