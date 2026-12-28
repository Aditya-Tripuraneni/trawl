// Package web_test opens the search page in a browser without a window.
package web_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/httpapi"
)

// backend gives every search the same answer.
type backend struct {
	httpapi.Backend
	result cluster.Result
}

func (b *backend) Search(context.Context, *trawlv1.SearchRequest) (*cluster.Result, error) {
	return &b.result, nil
}

func TestIncompleteAnswers(t *testing.T) {
	browser := findBrowser(t)
	busy := []cluster.Problem{{Shard: 1, Err: cluster.ErrBusy}}
	partial := []cluster.Problem{{Shard: 0, Err: cluster.ErrPartial}}
	none := &trawlv1.SearchStats{FilesTotal: 7}
	some := &trawlv1.SearchStats{FilesTotal: 7, FilesScanned: 1, FilesMatched: 1, LinesMatched: 1}
	files := []*trawlv1.FileMatch{{Repo: "r", Path: []byte("a.c"), MatchingLines: 1,
		Lines: []*trawlv1.LineMatch{{LineNumber: 3, Text: []byte("int x;")}}}}

	for _, tc := range []struct {
		name          string
		result        cluster.Result
		want, wantNot []string
	}{
		{"complete, nothing found", cluster.Result{Stats: none},
			[]string{"No matches in 7 files"}, []string{"missing", "Nothing found"}},
		{"a busy shard, nothing found", cluster.Result{Stats: none, Problems: busy},
			[]string{"Some matches may be missing: part 2 of the index had too many searches to do.", "Nothing found in the part that was searched"},
			[]string{"No matches", "7 files"}},
		{"lines left out, nothing found", cluster.Result{Stats: none, Problems: partial},
			[]string{"part 1 of the index could not search everything", "Nothing found in the part that was searched"},
			[]string{"No matches", "again"}}, // the same line would be left out again
		{"lines left out, one found", cluster.Result{Stats: some, Files: files, Problems: partial},
			[]string{"part 1 of the index could not search everything", "1 matching line in 1 file", "int x;"},
			[]string{"again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(httpapi.New(httpapi.Config{
				Backend: &backend{result: tc.result}, Registry: prometheus.NewRegistry(),
				DefaultTimeout: time.Minute, MaxTimeout: time.Minute, MaxConcurrent: 1,
			}))
			defer server.Close()
			checkPage(t, visibleText(t, browser, server.URL+"/?q=x"), tc.want, tc.wantNot)
		})
	}
}

// A shard that has sent enough lines names the other files without theirs.
func TestAnswersAtTheirSizeLimit(t *testing.T) {
	browser := findBrowser(t)
	stats := &trawlv1.SearchStats{FilesTotal: 7, FilesScanned: 2, FilesMatched: 2, LinesMatched: 25}
	line := []*trawlv1.LineMatch{{LineNumber: 3, Text: []byte("int x;")}}
	files := func(second []*trawlv1.LineMatch) []*trawlv1.FileMatch {
		return []*trawlv1.FileMatch{
			{Repo: "r", Path: []byte("a.c"), MatchingLines: 1, Lines: line},
			{Repo: "r", Path: []byte("b.c"), MatchingLines: 24, Lines: second},
		}
	}
	const hint = "The answer has reached its size limit, so use a narrower pattern or a file path."
	for _, tc := range []struct {
		name          string
		result        cluster.Result
		want, wantNot []string
	}{
		{"a file without its lines", cluster.Result{Stats: stats, Files: files(nil)},
			[]string{hint, "24 more matching lines not shown"}, nil},
		{"more lines than were asked for", cluster.Result{Stats: stats, Files: files(line)},
			[]string{"23 more matching lines not shown"}, []string{"size limit"}},
		// Here they are missing for lack of time, which the page says already.
		{"incomplete", cluster.Result{Stats: stats, Files: files(nil), Problems: []cluster.Problem{{Shard: 0, Err: cluster.ErrPartial}}},
			[]string{"Some matches may be missing", "24 more matching lines not shown"}, []string{"size limit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(httpapi.New(httpapi.Config{
				Backend: &backend{result: tc.result}, Registry: prometheus.NewRegistry(),
				DefaultTimeout: time.Minute, MaxTimeout: time.Minute, MaxConcurrent: 1,
			}))
			defer server.Close()
			checkPage(t, visibleText(t, browser, server.URL+"/?q=x"), tc.want, tc.wantNot)
		})
	}
}

// backendFunc answers each search by its own number, from 0.
type backendFunc struct {
	httpapi.Backend
	search func(n int) (*cluster.Result, error)
	n      atomic.Int32
}

func (b *backendFunc) Search(context.Context, *trawlv1.SearchRequest) (*cluster.Result, error) {
	return b.search(int(b.n.Add(1)) - 1)
}

func TestShowMore(t *testing.T) {
	browser := findBrowser(t)
	files := func(names ...string) *cluster.Result {
		r := &cluster.Result{Stats: &trawlv1.SearchStats{FilesTotal: 7, FilesScanned: 2, FilesMatched: 2, LinesMatched: 2}}
		for _, name := range names {
			r.Files = append(r.Files, &trawlv1.FileMatch{Repo: "r", Path: []byte(name), MatchingLines: 1,
				Lines: []*trawlv1.LineMatch{{LineNumber: 3, Text: []byte("in " + name)}}})
		}
		return r
	}
	for _, tc := range []struct {
		name          string
		second        *cluster.Result
		err           error
		want, wantNot []string
	}{
		{"answered", files("a.c", "b.c"), nil,
			[]string{"2 matching lines in 2 files", "in a.c", "in b.c"}, []string{"best 1 files", "More files"}},
		// What is already there stays, and the reason is next to the button.
		{"refused", nil, cluster.ErrBusy,
			[]string{"2 matching lines in 2 files", "Showing the best 1 files", "in a.c",
				"More files could not be loaded. Too many searches are running. Try again in a moment. Show more files"},
			[]string{"Searching"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			search := &backendFunc{search: func(n int) (*cluster.Result, error) {
				if n == 0 {
					return files("a.c"), nil
				}
				time.Sleep(400 * time.Millisecond) // until the page says that it is searching
				return tc.second, tc.err
			}}
			server := httptest.NewServer(clickMore(httpapi.New(httpapi.Config{
				Backend: search, Registry: prometheus.NewRegistry(),
				DefaultTimeout: time.Minute, MaxTimeout: time.Minute, MaxConcurrent: 1, MaxLarge: 1,
			})))
			defer server.Close()
			checkPage(t, visibleText(t, browser, server.URL+"/?q=x"), tc.want, tc.wantNot)
			if n := search.n.Load(); n != 2 {
				t.Errorf("the page searched %d times, want 2", n)
			}
		})
	}
}

// clickMore adds a script to the page that presses "Show more files" as soon as
// it can be seen. It leaves out the page's policy, which would not let that
// script run.
func clickMore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			next.ServeHTTP(w, r)
			return
		}
		page := httptest.NewRecorder()
		next.ServeHTTP(page, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page.Body, `<script type="module">
			const more = document.getElementById("more");
			const timer = setInterval(() => {
				if (more.hidden) return;
				clearInterval(timer);
				more.click();
			}, 10);
		</script>`)
	})
}

func checkPage(t *testing.T, text string, want, wantNot []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(text, s) {
			t.Errorf("the page does not say %q:\n%s", s, text)
		}
	}
	for _, s := range wantNot {
		if strings.Contains(text, s) {
			t.Errorf("the page says %q:\n%s", s, text)
		}
	}
}

func findBrowser(t *testing.T) string {
	for _, name := range []string{"google-chrome", "chromium", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	if os.Getenv("CI") != "" {
		t.Fatal("no Chrome or Chromium")
	}
	t.Skip("no Chrome or Chromium")
	return ""
}

var (
	unseen = regexp.MustCompile(`(?s)<(script|style)\b.*?</(script|style)>`)
	main   = regexp.MustCompile(`(?s)<main\b.*</main>`)
	tag    = regexp.MustCompile(`<[^>]*>`)
	spaces = regexp.MustCompile(`\s+`)
)

// visibleText returns what the main part of the page says once its scripts have
// run.
func visibleText(t *testing.T, browser, url string) string {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, browser, "--headless=new", "--user-data-dir="+t.TempDir(),
		// Nothing but the page: no questions, no updates, no access to a keychain.
		"--no-first-run", "--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--use-mock-keychain", "--password-store=basic", "--disable-gpu",
		"--virtual-time-budget=5000", "--dump-dom", url)
	cmd.WaitDelay = time.Second
	page, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", browser, err)
	}
	text := main.FindString(unseen.ReplaceAllString(string(page), ""))
	if text == "" {
		t.Fatalf("no main element in the page:\n%s", page)
	}
	return spaces.ReplaceAllString(html.UnescapeString(tag.ReplaceAllString(text, "")), " ")
}
