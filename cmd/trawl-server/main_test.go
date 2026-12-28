package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	opts, err := parseFlags([]string{"-shards", "a:1,b:1;a:2,b:2", "-backup-budget", "0", "-log-level", "warn"})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.cluster.Shards) != 2 || opts.cluster.Backup.Budget != 0 || opts.logLevel != slog.LevelWarn {
		t.Errorf("got %+v", opts)
	}
}

func TestParseFlagsRejects(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"", "-shards is required"},
		{"-shards a", "port"},
		{"-shards a:1 extra", "extra"},
		{"-shards a:1 -timeout 0s", "-timeout"},
		{"-shards a:1 -timeout 1m -max-timeout 30s", "-max-timeout"},
		{"-shards a:1 -max-concurrent 0", "-max-concurrent"},
	} {
		if _, err := parseFlags(strings.Fields(tc.args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want an error with %q", tc.args, err, tc.want)
		}
	}
}

func TestMaxLarge(t *testing.T) {
	for shards, want := range map[int]int{1: 32, 8: 4, 32: 1, 100: 1} {
		if got := maxLarge(shards); got != want {
			t.Errorf("%d shards: got %d, want %d", shards, got, want)
		}
	}
}

// A request that is running when the signal arrives still gets its answer.
func TestServeFinishesRunningRequests(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		_, _ = io.WriteString(w, "done")
	})}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + listener.Addr().String()
	ctx, signal := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, server, listener, time.Minute) }()

	type reply struct {
		body string
		err  error
	}
	replies := make(chan reply, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			replies <- reply{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		replies <- reply{string(body), err}
	}()
	<-started
	signal()

	// Shutdown closes the listener first, so refused connections show that it
	// has begun.
	for {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			break
		}
		conn.Close()
	}
	close(finish)
	if r := <-replies; r.err != nil || r.body != "done" {
		t.Errorf("running request got %q, %v", r.body, r.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("serve: %v", err)
	}
}

func TestServeCutsOffRequestsAfterTheGracePeriod(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
	})}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, signal := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, server, listener, time.Millisecond) }()
	go func() {
		if resp, err := http.Get("http://" + listener.Addr().String()); err == nil {
			resp.Body.Close()
		}
	}()
	<-started
	signal()
	if err := <-stopped; err == nil {
		t.Error("serve did not report that it cut a request off")
	}
	<-cancelled
}
