// Package web_test opens the search page in a browser without a window.
package web_test

import (
	"context"
	"html"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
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
			text := visibleText(t, browser, server.URL+"/?q=x")
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("the page does not say %q:\n%s", want, text)
				}
			}
			for _, not := range tc.wantNot {
				if strings.Contains(text, not) {
					t.Errorf("the page says %q:\n%s", not, text)
				}
			}
		})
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
