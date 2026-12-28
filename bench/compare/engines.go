package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// answer is what an engine found.
type answer struct {
	Files int64 `json:"files"`
	Lines int64 `json:"lines"` // matching lines; for Zoekt, matches
}

// engine is one of the tools compared. search returns the time from sending
// the query to holding the complete reply; decoding the reply is not included.
type engine interface {
	name() string
	search(context.Context, harness.Query) (answer, time.Duration, error)
}

// trawlEngine asks a query server, which asks one shard process per shard.
type trawlEngine struct {
	client             *api.Client
	maxFiles, maxLines int
}

func (e *trawlEngine) name() string { return "trawl" }

func (e *trawlEngine) search(ctx context.Context, q harness.Query) (answer, time.Duration, error) {
	start := time.Now()
	body, err := e.client.SearchRaw(ctx, q.API(e.maxFiles, e.maxLines))
	elapsed := time.Since(start)
	if err != nil {
		return answer{}, 0, err
	}
	var resp api.SearchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return answer{}, 0, err
	}
	if resp.Incomplete {
		return answer{}, 0, fmt.Errorf("incomplete answer: %+v", resp.Problems)
	}
	if want := min(e.maxFiles, int(resp.Stats.FilesMatched)); len(resp.Files) != want {
		return answer{}, 0, fmt.Errorf("got %d files, want %d", len(resp.Files), want)
	}
	return answer{Files: int64(resp.Stats.FilesMatched), Lines: int64(resp.Stats.LinesMatched)}, elapsed, nil
}

// ripgrepEngine runs one process per query. It has no index and reads every
// file, so its time includes starting up and walking the directory.
type ripgrepEngine struct {
	program string
	dir     string
	threads int
}

func (e *ripgrepEngine) name() string { return "ripgrep" }

func (e *ripgrepEngine) args(q harness.Query) []string {
	args := []string{
		"--no-config", "--color=never",
		// Search every file that was exported, as text, byte for byte.
		"--no-ignore", "--hidden", "--text", "--encoding=none",
		// It would use at most 12 threads by itself.
		"--threads=" + strconv.Itoa(e.threads),
		// Counting is the least work that gives exact totals. Printing every
		// match would only add output that the servers do not have to produce.
		"--count", "--no-filename",
	}
	if q.Literal {
		args = append(args, "--fixed-strings")
	}
	if q.CaseInsensitive {
		args = append(args, "--ignore-case")
	}
	return append(args, "--regexp="+q.Pattern, e.dir)
}

func (e *ripgrepEngine) search(ctx context.Context, q harness.Query) (answer, time.Duration, error) {
	cmd := exec.CommandContext(ctx, e.program, e.args(q)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	var exit *exec.ExitError
	noMatch := errors.As(err, &exit) && exit.ExitCode() == 1 && stderr.Len() == 0
	if err != nil && !noMatch {
		return answer{}, 0, fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	var a answer
	for line := range strings.Lines(stdout.String()) {
		n, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		if err != nil {
			return answer{}, 0, fmt.Errorf("unexpected output: %w", err)
		}
		a.Files++
		a.Lines += n
	}
	return a, elapsed, nil
}

// zoektEngine asks zoekt-webserver's JSON API.
type zoektEngine struct {
	label string
	url   string
	http  *http.Client
	opts  zoektOptions
}

// zoektOptions are the fields used of zoekt.SearchOptions.
type zoektOptions struct {
	ShardMaxMatchCount   int `json:",omitempty"`
	TotalMaxMatchCount   int `json:",omitempty"`
	MaxDocDisplayCount   int
	MaxMatchDisplayCount int
	MaxWallTime          time.Duration
}

// searchTimeout is long enough for the slowest patterns with a client on every
// core. A search that is cut short would be measured for doing less work.
const searchTimeout = 10 * time.Minute

// newZoekt returns two ways to ask Zoekt. The first examines everything, as
// Trawl and ripgrep do. The second is how Zoekt is normally used: it stops once
// it has found enough matches, so its totals are not exact.
func newZoekt(url string, client *http.Client, maxFiles, maxLines int) (exhaustive, limited *zoektEngine) {
	opts := zoektOptions{
		MaxDocDisplayCount:   maxFiles,
		MaxMatchDisplayCount: maxFiles * maxLines,
		MaxWallTime:          searchTimeout,
	}
	limited = &zoektEngine{label: "zoekt-limited", url: url, http: client, opts: opts}
	opts.ShardMaxMatchCount, opts.TotalMaxMatchCount = math.MaxInt32, math.MaxInt32
	exhaustive = &zoektEngine{label: "zoekt", url: url, http: client, opts: opts}
	return exhaustive, limited
}

func (e *zoektEngine) name() string { return e.label }

// zoektQuery writes q in Zoekt's query language. Zoekt compiles patterns so
// that ^ and $ match at lines, as the others do. Its negated classes also match
// a newline, so counts can differ for patterns that have one.
func zoektQuery(q harness.Query) string {
	pattern := q.Pattern
	if q.Literal {
		pattern = regexp.QuoteMeta(pattern) // which Zoekt turns back into a substring search
	}
	sensitive := "yes"
	if q.CaseInsensitive {
		sensitive = "no"
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(pattern)
	return `case:` + sensitive + ` content:"` + quoted + `"`
}

func (e *zoektEngine) search(ctx context.Context, q harness.Query) (answer, time.Duration, error) {
	request, err := json.Marshal(struct {
		Q    string
		Opts zoektOptions
	}{zoektQuery(q), e.opts})
	if err != nil {
		return answer{}, 0, err
	}
	start := time.Now()
	body, err := post(ctx, e.http, e.url+"/api/search", request)
	elapsed := time.Since(start)
	if err != nil {
		return answer{}, 0, err
	}
	var reply struct {
		Result struct {
			FileCount, MatchCount                int64
			Crashes, FilesSkipped, ShardsSkipped int
			Files                                []struct{ FileName string }
		}
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return answer{}, 0, err
	}
	r := reply.Result
	if r.Crashes > 0 {
		return answer{}, 0, errors.New("a Zoekt shard crashed")
	}
	if e.opts.ShardMaxMatchCount > 0 && (r.FilesSkipped > 0 || r.ShardsSkipped > 0) {
		return answer{}, 0, fmt.Errorf("Zoekt skipped %d files and %d shards, so it did less work than asked",
			r.FilesSkipped, r.ShardsSkipped)
	}
	return answer{Files: r.FileCount, Lines: r.MatchCount}, elapsed, nil
}

// waitForZoekt waits until Zoekt serves exactly the given number of files. It
// reports to be healthy before it has loaded its index, to be available sooner.
func waitForZoekt(ctx context.Context, client *http.Client, url string, files int64, exited <-chan struct{}) error {
	const timeout = 5 * time.Minute
	deadline := time.After(timeout)
	for {
		documents, err := zoektDocuments(ctx, client, url)
		if err != nil {
			return err
		}
		if documents == files {
			return nil
		}
		if documents > files {
			return fmt.Errorf("Zoekt indexed %d files, more than the %d that were exported", documents, files)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			return errors.New("Zoekt ended while it was loading its index")
		case <-deadline:
			return fmt.Errorf("Zoekt serves only %d of the %d exported files after %v", documents, files, timeout)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// zoektDocuments returns how many files Zoekt has indexed.
func zoektDocuments(ctx context.Context, client *http.Client, url string) (int64, error) {
	body, err := post(ctx, client, url+"/api/list", []byte(`{"Q":"repo:."}`))
	if err != nil {
		return 0, err
	}
	var reply struct {
		List struct {
			Stats struct{ Documents int64 }
		}
	}
	return reply.List.Stats.Documents, json.Unmarshal(body, &reply)
}

func post(ctx context.Context, client *http.Client, url string, request []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(request))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(body))
	}
	return body, nil
}
