// Command trawl searches code from the terminal, with output like grep's.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// Exit statuses, the same as grep's. As with grep, an error counts more than a
// match: 0 and 1 are only for complete answers.
const (
	exitMatch   = 0
	exitNoMatch = 1
	exitError   = 2
)

const usage = `Usage: trawl [options] PATTERN

Prints the lines that match PATTERN, a regular expression in RE2 syntax.
Options go before the pattern. Use -- before a pattern that starts with "-".

The exit status is 0 if lines match, 1 if none do, and 2 after an error or if
some matches may be missing.

`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stdout, os.Stderr, useColor(os.Stdout, os.Getenv))
	stop()
	os.Exit(status)
}

// useColor follows no-color.org. A character device is not always a terminal,
// but the others, such as /dev/null, do not mind.
func useColor(f *os.File, getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

type options struct {
	server string
	json   bool
	query  api.Query
}

func parseFlags(args []string, stderr io.Writer) (*options, error) {
	opts := &options{}
	q := &opts.query
	fs := flag.NewFlagSet("trawl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
		fs.PrintDefaults()
	}
	server := os.Getenv("TRAWL_SERVER")
	if server == "" {
		server = "http://localhost:8080"
	}
	fs.BoolVar(&q.CaseInsensitive, "i", false, "ignore case")
	fs.BoolVar(&q.Literal, "F", false, "take PATTERN as plain text")
	fs.StringVar(&q.Repo, "repo", "", "search only repositories whose name matches this `regex`")
	fs.StringVar(&q.File, "file", "", "search only files whose path matches this `regex`")
	fs.IntVar(&q.MaxFiles, "max-files", 50, "print matches from at most `N` files, best first")
	fs.IntVar(&q.MaxLines, "max-lines", 10, "print at most `N` lines per file")
	fs.DurationVar(&q.Timeout, "timeout", 10*time.Second, "give up after this long")
	fs.BoolVar(&opts.json, "json", false, "print the server's answer as JSON")
	fs.StringVar(&opts.server, "server", server, "`URL` of the trawl server; $TRAWL_SERVER sets the default")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	var err error
	switch {
	case fs.NArg() == 0:
		err = errors.New("no pattern given")
	case fs.NArg() > 1 && strings.HasPrefix(fs.Arg(1), "-"):
		err = fmt.Errorf("option %s must come before the pattern", fs.Arg(1))
	case fs.NArg() > 1:
		err = errors.New("more than one pattern given; put quotes around a pattern with spaces")
	case q.MaxFiles < 1 || q.MaxLines < 1:
		err = errors.New("-max-files and -max-lines must be at least 1")
	case q.Timeout <= 0:
		err = errors.New("-timeout must be positive")
	}
	if err != nil {
		fmt.Fprintf(stderr, "trawl: %v\nRun trawl -h for help.\n", err)
		return nil, err
	}
	q.Pattern = fs.Arg(0)
	return opts, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, color bool) int {
	opts, err := parseFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return exitError // parseFlags has explained it
	}
	answer, err := search(ctx, opts, stdout, color)
	if err != nil {
		// The text may quote the server or the pattern.
		fmt.Fprintf(stderr, "trawl: %s\n", visible(err.Error()))
		return exitError
	}

	if answer.Incomplete {
		var reasons []string
		for _, p := range answer.Problems {
			reasons = append(reasons, fmt.Sprintf("shard %d %s", p.Shard, visible(p.Message)))
		}
		fmt.Fprintf(stderr, "trawl: incomplete, some matches may be missing: %s\n", strings.Join(reasons, "; "))
	}
	if shown := countLines(answer.Files); shown < answer.Stats.LinesMatched && !opts.json {
		hint := "see -max-files and -max-lines"
		if atSizeLimit(answer) {
			hint = "the answer has reached its size limit, so use a narrower pattern or -file"
		}
		fmt.Fprintf(stderr, "trawl: printed %d of %d matching lines; %s\n", shown, answer.Stats.LinesMatched, hint)
	}
	switch {
	case answer.Incomplete:
		return exitError
	case answer.Stats.LinesMatched > 0:
		return exitMatch
	default:
		return exitNoMatch
	}
}

// atSizeLimit reports whether files came without lines because the answer was
// large enough. In an incomplete answer they do so for lack of time.
func atSizeLimit(answer *api.SearchResponse) bool {
	return !answer.Incomplete && slices.ContainsFunc(answer.Files, func(f api.File) bool { return len(f.Lines) == 0 })
}

// search asks the server and prints its answer.
func search(ctx context.Context, opts *options, stdout io.Writer, color bool) (*api.SearchResponse, error) {
	// The server keeps the time and explains a timeout. The client's own limit is
	// for a server that does not answer at all.
	client, err := api.NewClient(opts.server, &http.Client{Timeout: opts.query.Timeout + 5*time.Second})
	if err != nil {
		return nil, err
	}
	body, err := client.SearchRaw(ctx, opts.query)
	if err != nil {
		return nil, err
	}
	var answer api.SearchResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("the server's answer is not valid: %w", err)
	}
	if opts.json {
		_, err = stdout.Write(body)
	} else {
		w := bufio.NewWriter(stdout)
		printFiles(w, answer.Files, color)
		err = w.Flush()
	}
	if err != nil {
		return nil, fmt.Errorf("writing output: %w", err)
	}
	return &answer, nil
}

func countLines(files []api.File) uint64 {
	var n uint64
	for _, f := range files {
		n += uint64(len(f.Lines))
	}
	return n
}
