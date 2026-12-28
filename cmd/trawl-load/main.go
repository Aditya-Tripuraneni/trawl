// Command trawl-load measures how fast a trawl server answers.
//
// With -qps it is an open-loop generator: it sends requests on a fixed schedule
// whether or not earlier ones have been answered, as independent users would,
// and measures each from the moment it was due. A generator that waits for
// answers before it sends more goes quiet exactly while the server is stuck, and
// so records one slow request where users would have seen hundreds. This is
// known as coordinated omission.
//
// With -closed it does wait for answers. That finds the highest throughput, but
// its latencies say little about what users would see.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/queryfile"
)

type options struct {
	server      string
	queriesFile string
	load        load
	timeout     time.Duration
	maxFiles    int
	maxLines    int
	json        bool
}

func main() {
	opts, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trawl-load:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, opts, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "trawl-load:", err)
		os.Exit(1)
	}
}

func parseFlags(args []string) (*options, error) {
	opts := &options{}
	l := &opts.load
	fs := flag.NewFlagSet("trawl-load", flag.ContinueOnError)
	fs.StringVar(&opts.server, "server", "http://localhost:8080", "`URL` of the server to test")
	fs.StringVar(&opts.queriesFile, "queries", "", "`file` with one JSON query per line, from which each request picks at random")
	fs.Float64Var(&l.qps, "qps", 0, "send this many requests per second, on a fixed schedule")
	fs.IntVar(&l.clients, "closed", 0, "instead of -qps: `N` clients that each send a request as soon as the last is answered")
	fs.DurationVar(&l.duration, "duration", 30*time.Second, "how long to measure")
	fs.DurationVar(&l.warmup, "warmup", 5*time.Second, "send load for this long before measuring")
	fs.Uint64Var(&l.seed, "seed", 1, "random seed; the same seed sends the same queries in the same order")
	fs.IntVar(&l.maxOutstanding, "max-outstanding", 1000, "with -qps, the most requests waiting for an answer at once; more are sent late")
	fs.DurationVar(&opts.timeout, "timeout", 10*time.Second, "time limit for each search")
	fs.IntVar(&opts.maxFiles, "max-files", 0, "files to ask for per search; 0 is the server's default")
	fs.IntVar(&opts.maxLines, "max-lines", 0, "lines to ask for per file; 0 is the server's default")
	fs.BoolVar(&opts.json, "json", false, "print the results as JSON")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case fs.NArg() > 0:
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case opts.queriesFile == "":
		return nil, errors.New("-queries is required")
	case (l.qps > 0) == (l.clients > 0):
		return nil, errors.New("give either -qps or -closed, above 0")
	case l.duration <= 0 || l.warmup < 0:
		return nil, errors.New("-duration must be positive and -warmup not negative")
	case l.maxOutstanding < 1:
		return nil, errors.New("-max-outstanding must be at least 1")
	case opts.timeout <= 0:
		return nil, errors.New("-timeout must be positive")
	}
	return opts, nil
}

func run(ctx context.Context, opts *options, stdout io.Writer) error {
	queries, err := queryfile.Load(opts.queriesFile)
	if err != nil {
		return err
	}
	client, err := newSearchClient(opts)
	if err != nil {
		return err
	}
	m := opts.load.run(ctx, len(queries), func(ctx context.Context, i int) reply {
		return client.send(ctx, queries[i])
	})
	report := newReport(&opts.load, queries, m)
	if opts.json {
		err = report.writeJSON(stdout)
	} else {
		err = report.writeText(stdout)
	}
	if err != nil {
		return fmt.Errorf("writing the report: %w", err)
	}
	if report.OK+report.Incomplete == 0 {
		return errors.New("no request was answered")
	}
	return nil
}

type query = queryfile.Query

// searchClient sends queries to the server under test.
type searchClient struct {
	api  *api.Client
	opts *options
}

func newSearchClient(opts *options) (*searchClient, error) {
	connections := max(opts.load.maxOutstanding, opts.load.clients)
	client, err := api.NewClient(opts.server, &http.Client{
		// The server should give up by itself; this is for one that does not.
		Timeout: opts.timeout + time.Second,
		Transport: &http.Transport{
			// Keep every connection, or most requests would pay for a new one.
			MaxIdleConnsPerHost: connections,
			DisableCompression:  true,
		},
	})
	if err != nil {
		return nil, err
	}
	return &searchClient{client, opts}, nil
}

func (c *searchClient) send(ctx context.Context, q query) reply {
	body, err := c.api.SearchRaw(ctx, api.Query{
		Pattern:         q.Pattern,
		Literal:         q.Literal,
		CaseInsensitive: q.CaseInsensitive,
		MaxFiles:        c.opts.maxFiles,
		MaxLines:        c.opts.maxLines,
		Timeout:         c.opts.timeout,
	})
	// Taken before decoding, which is the generator's work and not the server's.
	return classify(time.Now(), body, err)
}
