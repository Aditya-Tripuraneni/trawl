package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func TestReadQueries(t *testing.T) {
	got, err := readQueries(strings.NewReader(`
{"name": "a-1", "group": "a", "pattern": "x", "literal": true, "case_insensitive": true}

{"name": "b-1", "group": "b", "pattern": "y.*"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (query{"a-1", "a", "x", true, true}) || got[1] != (query{"b-1", "b", "y.*", false, false}) {
		t.Errorf("got %+v", got)
	}
}

func TestReadQueriesRejects(t *testing.T) {
	const good = `{"name":"n","group":"g","pattern":"p"}`
	for _, tc := range []struct{ in, want string }{
		{"", "no queries"},
		{good + "\nnonsense", "line 2"},
		{`{"name":"n","group":"g"}`, "pattern"},
		{`{"name":"n","group":"g","pattern":"p","regex":true}`, "regex"},
		{good + good, "more than one"},
	} {
		if _, err := readQueries(strings.NewReader(tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want an error with %q", tc.in, err, tc.want)
		}
	}
}

func TestParseFlagsRejects(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"-qps 1", "-queries"},
		{"-queries f", "-qps or -closed"},
		{"-queries f -qps 1 -closed 1", "-qps or -closed"},
		{"-queries f -qps -1", "-qps or -closed"},
		{"-queries f -qps 1 -duration 0s", "-duration"},
		{"-queries f -qps 1 -max-outstanding 0", "-max-outstanding"},
		{"-queries f -qps 1 -timeout 0s", "-timeout"},
		{"-queries f -qps 1 extra", "extra"},
	} {
		if _, err := parseFlags(strings.Fields(tc.args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want an error with %q", tc.args, err, tc.want)
		}
	}
}

func TestSendClassifiesAnswers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query(); q.Get("q") {
		case "ok":
			if q.Get("literal") != "1" || q.Get("i") != "1" || q.Get("files") != "3" || q.Get("timeout") != "2s" {
				http.Error(w, "wrong parameters: "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"files":[],"incomplete":false}`))
		case "incomplete":
			_, _ = w.Write([]byte(`{"files":[],"incomplete":true}`))
		case "timeout":
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`{"error":{"code":"timeout","message":"too slow"}}`))
		case "refused":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"overloaded","message":"busy"}}`))
		case "broken":
			_, _ = w.Write([]byte(`<html>`))
		}
	}))
	defer server.Close()
	client, err := newSearchClient(&options{server: server.URL, timeout: 2 * time.Second, maxFiles: 3, load: load{clients: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for pattern, want := range map[string]outcome{
		"ok": ok, "incomplete": incomplete, "timeout": timedOut, "refused": failed, "broken": failed,
	} {
		got := client.send(t.Context(), query{Pattern: pattern, Literal: true, CaseInsensitive: true})
		if got.outcome != want {
			t.Errorf("%s: got outcome %d (%v), want %d", pattern, got.outcome, got.err, want)
		}
	}
}

func TestSendTimesOutByItself(t *testing.T) {
	stuck := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stuck }))
	defer server.Close()
	defer close(stuck)
	client, err := api.NewClient(server.URL, &http.Client{Timeout: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c := &searchClient{client, &options{timeout: time.Minute}}
	if got := c.send(t.Context(), query{Pattern: "x"}); got.outcome != timedOut {
		t.Errorf("got outcome %d (%v), want a timeout", got.outcome, got.err)
	}
}

func TestRunFailsWithoutAnyAnswer(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queries")
	if err := os.WriteFile(file, []byte(`{"name":"n","group":"g","pattern":"p"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := parseFlags([]string{"-queries", file, "-closed", "1", "-duration", "10ms", "-warmup", "0s", "-server", "http://127.0.0.1:1", "-json"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), opts, io.Discard); err == nil {
		t.Error("run succeeded without a server")
	}
}
