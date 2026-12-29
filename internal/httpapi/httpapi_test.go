package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster/shardtest"
	"github.com/Aditya-Tripuraneni/trawl/internal/httpapi"
)

// site is a query server in front of fake shards, all in memory.
type site struct {
	t      *testing.T
	client *http.Client
	status *http.Client // for the other address, with /metrics and /readyz
}

// newSite expects the shards to be running already, except for those that the
// test wants to be down.
func newSite(t *testing.T, network *shardtest.Network, shards string, options ...func(*httpapi.Config)) *site {
	t.Helper()
	c, registry := newCluster(t, network, shards)
	cfg := httpapi.Config{
		Backend:        c,
		Registry:       registry,
		DefaultTimeout: 10 * time.Second,
		MaxTimeout:     30 * time.Second,
		MaxConcurrent:  10,
		MaxLarge:       2,
	}
	for _, option := range options {
		option(&cfg)
	}
	server := httptest.NewTestServer(t, httpapi.New(cfg))
	status := httptest.NewTestServer(t, httpapi.NewStatus(c, registry, slog.New(slog.DiscardHandler)))
	return &site{t: t, client: server.Client(), status: status.Client()}
}

func newCluster(t *testing.T, network *shardtest.Network, shards string) (*cluster.Cluster, *prometheus.Registry) {
	t.Helper()
	topology, err := cluster.ParseTopology(shards)
	if err != nil {
		t.Fatal(err)
	}
	network.Place(topology)
	registry := prometheus.NewRegistry()
	clusterConfig := cluster.DefaultConfig(topology)
	clusterConfig.Dial = network.Dial
	clusterConfig.Metrics = registry
	c, err := cluster.New(clusterConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, registry
}

func (s *site) get(path string) (status int, header http.Header, body []byte) {
	s.t.Helper()
	return s.getFrom(s.client, path)
}

func (s *site) getStatus(path string) (status int, body []byte) {
	s.t.Helper()
	status, _, body = s.getFrom(s.status, path)
	return status, body
}

func (s *site) getFrom(client *http.Client, path string) (status int, header http.Header, body []byte) {
	s.t.Helper()
	resp, err := client.Get("http://trawl.test" + path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

func (s *site) search(path string) *api.SearchResponse {
	s.t.Helper()
	status, header, body := s.get(path)
	if status != http.StatusOK {
		s.t.Fatalf("GET %s: status %d: %s", path, status, body)
	}
	if got := header.Get("Content-Type"); got != "application/json" {
		s.t.Errorf("GET %s: content type %q", path, got)
	}
	var resp api.SearchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		s.t.Fatalf("GET %s: %v in %s", path, err, body)
	}
	return &resp
}

func (s *site) wantError(path string, wantStatus int, wantCode api.ErrorCode, wantMessage string) {
	s.t.Helper()
	status, _, body := s.get(path)
	var resp api.ErrorResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		s.t.Errorf("GET %s: body is not a JSON error: %s", path, body)
		return
	}
	if status != wantStatus || resp.Error.Code != wantCode || !strings.Contains(resp.Error.Message, wantMessage) {
		s.t.Errorf("GET %s: got %d %s %q, want %d %s and a message with %q",
			path, status, resp.Error.Code, resp.Error.Message, wantStatus, wantCode, wantMessage)
	}
}

var oneMatch = &trawlv1.SearchResponse{
	Files: []*trawlv1.FileMatch{{
		Repo: "linux", Path: []byte("mm/slab.c"), Score: 2.5, MatchingLines: 3,
		Lines: []*trawlv1.LineMatch{{
			LineNumber: 7, Text: []byte("void *kmalloc(void)"), MatchOffsets: []uint32{6, 13},
		}},
	}},
	Stats:      &trawlv1.SearchStats{FilesMatched: 1, LinesMatched: 3, FilesScanned: 5, FilesTotal: 100, EngineMicros: 42},
	Generation: "g1",
}

func TestSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Delay(25*time.Millisecond, shardtest.Answer(oneMatch)))
		s := newSite(t, network, "a:1")
		status, _, body := s.get("/api/search?q=kmalloc")
		want := `{"files":[{"repo":"linux","path":"mm/slab.c","score":2.5,"matching_lines":3,` +
			`"lines":[{"number":7,"text":"void *kmalloc(void)","ranges":[{"begin":6,"end":13}],"truncated":false}]}],` +
			`"stats":{"files_matched":1,"lines_matched":3,"files_scanned":5,"files_total":100,"engine_micros":42},` +
			`"incomplete":false,"generations":["g1"],"elapsed_ms":25}`
		if status != http.StatusOK || strings.TrimSpace(string(body)) != want {
			t.Errorf("got %d\n%s\nwant\n%s", status, body, want)
		}
	})
}

func TestSearchWithoutMatchesHasNoNulls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(&trawlv1.SearchResponse{}))
		s := newSite(t, network, "a:1")
		if _, _, body := s.get("/api/search?q=x"); bytes.Contains(body, []byte("null")) {
			t.Errorf("clients would have to handle null: %s", body)
		}
	})
}

func TestSearchParameters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got *trawlv1.SearchRequest
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, func(_ context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			got = req
			return &trawlv1.SearchResponse{}, nil
		})
		s := newSite(t, network, "a:1")

		query := api.Query{
			Pattern: "a+b &c", Literal: true, CaseInsensitive: true, Repo: "^linux$", File: `\.c$`,
			MaxFiles: 7, MaxLines: 3, Timeout: 2 * time.Second,
		}
		s.search("/api/search?" + query.Values().Encode())
		if got.Pattern != "a+b &c" || !got.Literal || !got.CaseInsensitive || got.RepoFilter != "^linux$" ||
			got.PathFilter != `\.c$` || got.MaxFiles != 7 || got.MaxLinesPerFile != 3 {
			t.Errorf("shard got %v", got)
		}
		if got.TimeBudgetMs == 0 || got.TimeBudgetMs >= 2000 {
			t.Errorf("shard may take %dms, want a little less than 2s", got.TimeBudgetMs)
		}

		s.search("/api/search?q=x&literal=0&i=false&files=4000000&lines=4000000&timeout=1h")
		if got.Literal || got.CaseInsensitive {
			t.Errorf("explicit false was read as true: %v", got)
		}
		if got.MaxFiles != 1000 || got.MaxLinesPerFile != 1000 {
			t.Errorf("limits not capped: %d files, %d lines", got.MaxFiles, got.MaxLinesPerFile)
		}
		if got.TimeBudgetMs >= 30_000 {
			t.Errorf("timeout not capped: shard may take %dms", got.TimeBudgetMs)
		}
	})
}

func TestBadRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		invalid := shardtest.Fail(codes.InvalidArgument, "missing closing ): (")
		a, b := network.Start("a:1", nil, invalid), network.Start("b:1", nil, invalid)
		s := newSite(t, network, "a:1,b:1")

		s.wantError("/api/search", 400, api.CodeInvalidQuery, "empty")
		s.wantError("/api/search?q=", 400, api.CodeInvalidQuery, "empty")
		s.wantError("/api/search?q=%ff", 400, api.CodeInvalidQuery, "UTF-8")
		s.wantError("/api/search?q=a&repo=%ff", 400, api.CodeInvalidQuery, "UTF-8")
		s.wantError("/api/search?q=100%", 400, api.CodeInvalidRequest, "%")
		s.wantError("/api/search?q=a&literal=maybe", 400, api.CodeInvalidRequest, "literal")
		s.wantError("/api/search?q=a&i=2", 400, api.CodeInvalidRequest, "i")
		s.wantError("/api/search?q=a&files=-1", 400, api.CodeInvalidRequest, "files")
		s.wantError("/api/search?q=a&lines=many", 400, api.CodeInvalidRequest, "lines")
		s.wantError("/api/search?q=a&timeout=5", 400, api.CodeInvalidRequest, "timeout")
		s.wantError("/api/search?q=a&timeout=0s", 400, api.CodeInvalidRequest, "timeout")
		if n := a.Calls() + b.Calls(); n != 0 {
			t.Errorf("shards saw %d malformed requests", n)
		}

		s.wantError("/api/search?q=(", 400, api.CodeInvalidQuery, "missing closing )")
		if n := a.Calls() + b.Calls(); n != 1 {
			t.Errorf("invalid pattern was sent %d times, want once", n)
		}
	})
}

func TestShardsDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		a := network.Start("a:1", nil, shardtest.Answer(oneMatch))
		s := newSite(t, network, "a:1;secret-host:1")

		got := s.search("/api/search?q=kmalloc")
		if !got.Incomplete || len(got.Files) != 1 {
			t.Errorf("one shard down: got %+v, want one file, marked incomplete", got)
		}
		if len(got.Problems) != 1 || got.Problems[0].Shard != 1 || got.Problems[0].Message == "" {
			t.Errorf("one shard down: problems are %+v", got.Problems)
		} else if strings.Contains(got.Problems[0].Message, "secret-host") {
			t.Errorf("message tells outsiders about our network: %q", got.Problems[0].Message)
		}

		a.Stop()
		s.wantError("/api/search?q=kmalloc", 503, api.CodeUnavailable, "")
	})
}

func TestSearchTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		a := network.Start("a:1", nil, shardtest.Answer(oneMatch))
		network.Start("b:1", nil, shardtest.Hang)
		s := newSite(t, network, "a:1;b:1")

		start := time.Now()
		if got := s.search("/api/search?q=x&timeout=300ms"); !got.Incomplete || len(got.Files) != 1 {
			t.Errorf("one shard hanging: got %+v, want one file, marked incomplete", got)
		}
		if elapsed := time.Since(start); elapsed != 300*time.Millisecond {
			t.Errorf("took %v, want 300ms", elapsed)
		}

		a.SetSearch(shardtest.Hang)
		s.wantError("/api/search?q=x&timeout=300ms", 504, api.CodeTimeout, "")
	})
}

func TestClientDisconnectStopsTheShards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running atomic.Int32
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
			running.Add(1)
			defer running.Add(-1)
			return shardtest.Hang(ctx, req)
		})
		s := newSite(t, network, "a:1")
		ctx, cancel := context.WithCancel(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://trawl.test/api/search?q=x", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := s.client.Do(req)
			done <- err
		}()
		synctest.Wait()
		if running.Load() != 1 {
			t.Fatal("the search did not start")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("client got %v", err)
		}
		synctest.Wait()
		if running.Load() != 0 {
			t.Error("the shard is still searching for a client that has left")
		}
		if got := s.metric("trawl_searches_total", "outcome", "cancelled"); got != 1 {
			t.Errorf("counted %v cancelled searches, want 1", got)
		}
	})
}

func TestTooManySearches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Delay(time.Second, shardtest.Answer(oneMatch)))
		s := newSite(t, network, "a:1", func(cfg *httpapi.Config) { cfg.MaxConcurrent = 2 })
		done := make(chan int, 2)
		for range 2 {
			go func() {
				status, _, _ := s.get("/api/search?q=x")
				done <- status
			}()
		}
		synctest.Wait()

		s.wantError("/api/search?q=x", 503, api.CodeOverloaded, "")
		if _, header, _ := s.get("/api/search?q=x"); header.Get("Retry-After") == "" {
			t.Error("no Retry-After header")
		}
		if status, _, _ := s.get("/healthz"); status != http.StatusOK {
			t.Errorf("health check gives %d under load", status)
		}
		for range 2 {
			if status := <-done; status != http.StatusOK {
				t.Errorf("an accepted search got status %d", status)
			}
		}
		s.search("/api/search?q=x") // there is room again
	})
}

// largeAnswers makes a shard take a while for searches that ask for many lines
// of more than one file.
func largeAnswers(d time.Duration) shardtest.SearchFunc {
	quick := shardtest.Answer(oneMatch)
	slow := shardtest.Delay(d, quick)
	return func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
		if req.MaxFiles != 1 && req.MaxLinesPerFile == 1000 {
			return slow(ctx, req)
		}
		return quick(ctx, req)
	}
}

func TestMixtureOfGenerationsIsExplained(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(oneMatch))
		network.Start("b:1", nil, shardtest.Answer(&trawlv1.SearchResponse{Generation: "g2"}))
		s := newSite(t, network, "a:1;b:1")
		got := s.search("/api/search?q=x")
		if !got.Incomplete || !slices.Equal(got.Generations, []string{"g1", "g2"}) {
			t.Errorf("incomplete %v, generations %v; want both, marked incomplete", got.Incomplete, got.Generations)
		}
		if len(got.Problems) != 1 || got.Problems[0].Shard != 1 || !strings.Contains(got.Problems[0].Message, "another version") {
			t.Errorf("problems: got %+v, want one for shard 1 that names the reason", got.Problems)
		}
	})
}

func TestLargeSearchesAreLimited(t *testing.T) {
	const large = "/api/search?q=x&files=1000&lines=1000"
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, largeAnswers(5*time.Second))
		s := newSite(t, network, "a:1", func(cfg *httpapi.Config) { cfg.MaxLarge, cfg.MaxConcurrent = 2, 4 })
		running := make(chan int, 2)
		for range 2 {
			go func() {
				status, _, _ := s.get(large)
				running <- status
			}()
		}
		synctest.Wait()

		// Many more than there is room for, of either kind.
		waiting := make(chan int, 10)
		for range 10 {
			go func() {
				status, header, _ := s.get(large)
				if header.Get("Retry-After") == "" {
					t.Error("a large search was refused without Retry-After")
				}
				waiting <- status
			}()
		}
		synctest.Wait()
		start := time.Now()
		for _, path := range []string{"/api/search?q=x", "/api/search?q=x&files=1000&lines=1", "/api/search?q=x&files=1&lines=1000"} {
			s.search(path)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("ordinary searches waited %v behind large ones", waited)
		}
		for range 10 {
			if status := <-waiting; status != http.StatusServiceUnavailable {
				t.Errorf("a large search without room got status %d", status)
			}
		}
		if waited := time.Since(start); waited != time.Second {
			t.Errorf("large searches were refused after %v, want 1s", waited)
		}
		for range 2 {
			if status := <-running; status != http.StatusOK {
				t.Errorf("a large search with room got status %d", status)
			}
		}
		s.search(large) // there is room again
	})
}

// The time that a large search waits for others is part of its own timeout.
func TestLargeSearchWithShortTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, largeAnswers(5*time.Second))
		s := newSite(t, network, "a:1", func(cfg *httpapi.Config) { cfg.MaxLarge = 1 })
		running := make(chan struct{})
		go func() {
			defer close(running)
			s.search("/api/search?q=x&lines=1000")
		}()
		synctest.Wait()
		start := time.Now()
		status, _, body := s.get("/api/search?q=x&lines=1000&timeout=100ms")
		if took := time.Since(start); status != http.StatusServiceUnavailable || took != 100*time.Millisecond {
			t.Errorf("got status %d after %v, want 503 after 100ms", status, took)
		}
		if !strings.Contains(string(body), "with large answers") {
			t.Errorf("the answer does not say what there are too many of: %s", body)
		}
		<-running
	})
}

func TestLargeSearchesWaitForEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, largeAnswers(300*time.Millisecond))
		s := newSite(t, network, "a:1", func(cfg *httpapi.Config) { cfg.MaxLarge = 1 })
		start := time.Now()
		answers := make(chan int, 3)
		for range 3 {
			go func() {
				// The usual 50 files make this a large search too.
				status, _, _ := s.get("/api/search?q=x&lines=1000")
				answers <- status
			}()
		}
		for range 3 {
			if status := <-answers; status != http.StatusOK {
				t.Errorf("got status %d", status)
			}
		}
		if took := time.Since(start); took != 900*time.Millisecond {
			t.Errorf("three took %v, want 300ms each, one after the other", took)
		}
	})
}

func TestWrongShards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(oneMatch)).SetIdentity(shardtest.Identity{Shard: 0, Count: 3})
		s := newSite(t, network, "a:1")
		s.wantError("/api/search?q=x", 503, api.CodeUnavailable, "set up for another index")
	})
}

func TestBusyShards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		a := network.Start("a:1", nil, shardtest.Answer(oneMatch))
		busy := shardtest.Fail(codes.ResourceExhausted, "too many searches are waiting")
		network.Start("b:1", nil, busy)
		s := newSite(t, network, "a:1;b:1")

		got := s.search("/api/search?q=x")
		if !got.Incomplete || len(got.Problems) != 1 || got.Problems[0].Message != "had too many searches to do" {
			t.Errorf("one shard busy: incomplete %v, problems %+v", got.Incomplete, got.Problems)
		}

		a.SetSearch(busy)
		s.wantError("/api/search?q=x", 503, api.CodeOverloaded, "")
		if _, header, _ := s.get("/api/search?q=x"); header.Get("Retry-After") == "" {
			t.Error("no Retry-After header")
		}
	})
}

func TestInvalidUTF8(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, shardtest.Answer(&trawlv1.SearchResponse{
			Files: []*trawlv1.FileMatch{{
				Repo: "r", Path: []byte("d\xe9j\xe0.c"), MatchingLines: 1,
				Lines: []*trawlv1.LineMatch{{
					LineNumber: 1, Text: []byte("\xff\xfe <b>caf\xe9</b>"), MatchOffsets: []uint32{6, 10},
				}},
			}},
		}))
		s := newSite(t, network, "a:1")
		_, _, body := s.get("/api/search?q=caf")
		if !utf8.Valid(body) {
			t.Fatalf("body is not valid UTF-8: %q", body)
		}
		f := s.search("/api/search?q=caf").Files[0]
		if want := "d\uFFFDj\uFFFD.c"; f.Path != want {
			t.Errorf("path: got %q, want %q", f.Path, want)
		}
		line := f.Lines[0]
		if want := "\uFFFD\uFFFD <b>caf\uFFFD</b>"; line.Text != want {
			t.Errorf("text: got %q, want %q", line.Text, want)
		}
		if got := line.Text[line.Ranges[0].Begin:line.Ranges[0].End]; got != "caf\uFFFD" {
			t.Errorf("the range covers %q, want the match", got)
		}
	})
}

func TestHealthAndReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		s := newSite(t, network, "a:1,b:1")
		if status, _, _ := s.get("/healthz"); status != http.StatusOK {
			t.Errorf("/healthz without shards: status %d, want 200: the process itself is fine", status)
		}
		if status, _ := s.getStatus("/readyz"); status != http.StatusServiceUnavailable {
			t.Errorf("/readyz without shards: status %d, want 503", status)
		}
		b := network.Start("b:1", &trawlv1.InfoResponse{Generation: "g1"}, shardtest.Answer(oneMatch))
		time.Sleep(5 * time.Second) // to reconnect
		if status, body := s.getStatus("/readyz"); status != http.StatusOK {
			t.Errorf("/readyz with one of two replicas: status %d: %s", status, body)
		}
		b.SetServing(false)
		time.Sleep(2 * time.Second) // until every replica has been asked again
		if status, _ := s.getStatus("/readyz"); status != http.StatusServiceUnavailable {
			t.Errorf("/readyz with a replica that is not serving: status %d, want 503", status)
		}
	})
}

// The metrics name the hosts of the shards, which are nobody else's business.
func TestUsersCannotSeeTheStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("inner-host:9000", &trawlv1.InfoResponse{}, shardtest.Answer(oneMatch))
		s := newSite(t, network, "inner-host:9000")
		s.search("/api/search?q=x")
		for _, path := range []string{"/metrics", "/readyz"} {
			if status, _, body := s.get(path); status != http.StatusNotFound || bytes.Contains(body, []byte("inner-host")) {
				t.Errorf("users get status %d for %s: %.200s", status, path, body)
			}
			if status, body := s.getStatus(path); status != http.StatusOK {
				t.Errorf("status %d for %s on its own address: %.200s", status, path, body)
			}
		}
	})
}

func TestInfo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		s := newSite(t, network, "a:1;b:1")
		s.wantError("/api/info", 503, api.CodeUnavailable, "")
		network.Start("a:1", &trawlv1.InfoResponse{Generation: "g", Files: 3, ContentBytes: 20, IndexBytes: 10}, shardtest.Hang)
		time.Sleep(5 * time.Second)
		status, _, body := s.get("/api/info")
		var got api.InfoResponse
		if err := json.Unmarshal(body, &got); err != nil || status != http.StatusOK {
			t.Fatalf("status %d, %v: %s", status, err, body)
		}
		if got.Shards != 2 || got.Files != 3 || got.ContentBytes != 20 || got.IndexBytes != 10 || !got.Incomplete || len(got.Problems) != 1 {
			t.Errorf("got %+v, want shard 0's numbers, marked incomplete", got)
		}
	})
}

func TestMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		a := network.Start("a:1", nil, shardtest.Answer(oneMatch))
		b := network.Start("b:1", nil, shardtest.Answer(oneMatch))
		s := newSite(t, network, "a:1;b:1")
		s.get("/api/search?q=x")
		s.get("/api/search?q=")
		b.Stop()
		s.get("/api/search?q=x")
		a.Stop()
		s.get("/api/search?q=x")
		for outcome, want := range map[string]float64{
			"complete": 1, "incomplete": 1, "invalid": 1, "unavailable": 1, "timeout": 0, "overloaded": 0, "cancelled": 0, "error": 0,
		} {
			if got := s.metric("trawl_searches_total", "outcome", outcome); got != want {
				t.Errorf("%s searches: got %v, want %v", outcome, got, want)
			}
		}
		_, body := s.getStatus("/metrics")
		for _, name := range []string{
			"trawl_search_seconds_count 2", "trawl_replica_search_seconds_bucket", "trawl_replica_errors_total",
			"trawl_backup_requests_total", "trawl_backup_wins_total", "trawl_failovers_total", "trawl_replicas_in_cooldown",
		} {
			if !bytes.Contains(body, []byte(name)) {
				t.Errorf("/metrics has no %q", name)
			}
		}
	})
}

// metric reads one labelled counter from /metrics, and -1 if it is not there.
func (s *site) metric(name, label, value string) float64 {
	s.t.Helper()
	_, body := s.getStatus("/metrics")
	prefix := name + "{" + label + `="` + value + `"} `
	for line := range strings.Lines(string(body)) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			var v float64
			if err := json.Unmarshal([]byte(rest), &v); err != nil {
				s.t.Fatal(err)
			}
			return v
		}
	}
	return -1
}

func TestSecurityHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, shardtest.NewNetwork(t), "a:1")
		for _, path := range []string{"/", "/api/search?q=x", "/api/info", "/healthz", "/no-such-page"} {
			_, header, _ := s.get(path)
			csp := header.Get("Content-Security-Policy")
			for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'", "require-trusted-types-for 'script'"} {
				if !strings.Contains(csp, want) {
					t.Errorf("GET %s: CSP %q lacks %q", path, csp, want)
				}
			}
			if strings.Contains(csp, "unsafe") {
				t.Errorf("GET %s: CSP is weakened: %q", path, csp)
			}
			for name, want := range map[string]string{
				"X-Content-Type-Options":       "nosniff",
				"X-Frame-Options":              "DENY",
				"Referrer-Policy":              "no-referrer",
				"Cross-Origin-Resource-Policy": "same-origin",
				"Cross-Origin-Opener-Policy":   "same-origin",
			} {
				if got := header.Get(name); got != want {
					t.Errorf("GET %s: %s is %q, want %q", path, name, got, want)
				}
			}
		}
	})
}

func TestRouting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, shardtest.NewNetwork(t), "a:1")
		if status, _, _ := s.get("/no-such-page"); status != http.StatusNotFound {
			t.Errorf("unknown path: status %d, want 404", status)
		}
		resp, err := s.client.PostForm("http://trawl.test/api/search", url.Values{"q": {"x"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST: status %d, want 405", resp.StatusCode)
		}
	})
}

// brokenBackend fails in a way that the handler does not know.
type brokenBackend struct{ httpapi.Backend }

func (brokenBackend) Search(context.Context, *trawlv1.SearchRequest) (*cluster.Result, error) {
	return nil, errors.New("password=hunter2")
}

func TestUnexpectedErrorsAreNotShownToUsers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, shardtest.NewNetwork(t), "a:1", func(cfg *httpapi.Config) { cfg.Backend = brokenBackend{} })
		s.wantError("/api/search?q=x", 500, api.CodeInternal, "")
		if _, _, body := s.get("/api/search?q=x"); bytes.Contains(body, []byte("hunter2")) {
			t.Errorf("internal error text sent to the user: %s", body)
		}
	})
}
