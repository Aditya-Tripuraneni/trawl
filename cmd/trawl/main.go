// Command trawl searches code from the terminal, with output like grep's: the git
// project of the current directory, or what a trawl-server has.
package main

import (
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

Prints the lines that match PATTERN, a regular expression in RE2 syntax. Use --
before a pattern that starts with "-".

It searches the last commit of the git project that you are in. The first search
builds an index, and leaves a server in the background that makes the next ones
fast. That server follows new commits, and stops after 30 minutes without a search.
With -server, it asks a trawl server instead.

The exit status is 0 if lines match, 1 if none do, and 2 after an error or if
some matches may be missing.

`

func main() {
	if len(os.Args) == 3 && os.Args[1] == serveProject {
		os.Exit(runProjectServer(os.Args[2]))
	}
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
	server string // "" for the project of the current directory
	json   bool
	query  api.Query

	// Each of these goes without a pattern.
	status, stop, clear bool
	mcp, setup, version bool
}

func (o *options) needsPattern() bool {
	return !(o.status || o.stop || o.clear || o.mcp || o.setup || o.version)
}

// parseFlags prints the help to stdout if args ask for it, and else explains errors
// on stderr.
func parseFlags(args []string, stdout, stderr io.Writer) (*options, error) {
	opts := &options{}
	q := &opts.query
	fs := flag.NewFlagSet("trawl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&q.CaseInsensitive, "i", false, "ignore case")
	fs.BoolVar(&q.Literal, "F", false, "take PATTERN as plain text")
	fs.StringVar(&q.Repo, "repo", "", "search only repositories whose name matches this `regex`")
	fs.StringVar(&q.File, "file", "", "search only files whose path matches this `regex`")
	fs.IntVar(&q.MaxFiles, "max-files", 50, "print matches from at most `N` files, best first")
	fs.IntVar(&q.MaxLines, "max-lines", 10, "print at most `N` lines per file")
	fs.DurationVar(&q.Timeout, "timeout", 10*time.Second, "give up after this long")
	fs.BoolVar(&opts.json, "json", false, "print the answer as JSON")
	fs.StringVar(&opts.server, "server", os.Getenv("TRAWL_SERVER"), "`URL` of a trawl server to ask; $TRAWL_SERVER sets the default")
	fs.BoolVar(&opts.status, "status", false, "list the projects that have an index, instead of searching")
	fs.BoolVar(&opts.stop, "stop", false, "stop the servers in the background, instead of searching")
	fs.BoolVar(&opts.clear, "clear", false, "stop the servers in the background and delete all indexes, instead of searching")
	fs.BoolVar(&opts.setup, "setup", false, "connect the coding agents on this machine to trawl, after asking")
	fs.BoolVar(&opts.mcp, "mcp", false, "answer a coding agent, which starts trawl with this option, over stdin and stdout")
	fs.BoolVar(&opts.version, "version", false, "print the version")
	patterns, err := parseAnywhere(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		fs.SetOutput(stdout)
		fs.PrintDefaults()
		return nil, err
	}
	switch {
	case err != nil:
	case !opts.needsPattern():
		if len(patterns) > 0 {
			err = errors.New("-status, -stop, -clear, -setup, -mcp and -version go without a pattern")
		}
	case len(patterns) == 0:
		err = errors.New("no pattern given")
	case len(patterns) > 1:
		err = errors.New("more than one pattern given; put quotes around a pattern with spaces, and use -file to search only some files")
	case q.MaxFiles < 1 || q.MaxLines < 1 || q.MaxFiles > api.MaxLimit || q.MaxLines > api.MaxLimit:
		err = fmt.Errorf("-max-files and -max-lines must be between 1 and %d", api.MaxLimit)
	case q.Timeout <= 0:
		err = errors.New("-timeout must be positive")
	}
	if err != nil {
		fmt.Fprintf(stderr, "trawl: %v\nRun trawl -h for help.\n", err)
		return nil, err
	}
	if len(patterns) > 0 {
		q.Pattern = patterns[0]
	}
	return opts, nil
}

// parseAnywhere is fs.Parse for options that may also come after other arguments,
// which it returns. After "--" there are only others.
func parseAnywhere(fs *flag.FlagSet, args []string) (others []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return others, nil
		}
		if parsed := len(args) - len(rest); parsed > 0 && args[parsed-1] == "--" {
			return append(others, rest...), nil
		}
		others = append(others, rest[0])
		args = rest[1:]
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, color bool) int {
	opts, err := parseFlags(args, stdout, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return exitError // parseFlags has explained it
	}
	if !opts.needsPattern() {
		if err := manage(ctx, opts, stdout); err != nil {
			fmt.Fprintf(stderr, "trawl: %s\n", visible(err.Error()))
			return exitError
		}
		return 0
	}
	var answer *api.SearchResponse
	if opts.server == "" {
		answer, err = searchProject(ctx, opts, stdout, stderr, color)
	} else {
		answer, err = searchServer(ctx, opts, stdout, color)
	}
	if err != nil {
		// The text may quote the server or the pattern.
		fmt.Fprintf(stderr, "trawl: %s\n", visible(err.Error()))
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == api.CodeInvalidQuery && !opts.query.Literal {
			fmt.Fprintln(stderr, "trawl: use -F to search for plain text instead of a regular expression")
		}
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

// searchServer asks a trawl server and prints its answer.
func searchServer(ctx context.Context, opts *options, stdout io.Writer, color bool) (*api.SearchResponse, error) {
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
		err = printAnswer(stdout, answer.Files, color, func(f api.File) string { return f.Repo + "/" + f.Path })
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
