package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster/shardtest"
	"github.com/Aditya-Tripuraneni/trawl/internal/httpapi"
)

// longAnswer has about a megabyte in each file, far more than a connection takes
// before its client reads.
func longAnswer(files int) shardtest.SearchFunc {
	r := &trawlv1.SearchResponse{Stats: &trawlv1.SearchStats{}, Generation: "g"}
	for i := range files {
		r.Files = append(r.Files, &trawlv1.FileMatch{Repo: "r", Path: fmt.Append(nil, i), MatchingLines: 1,
			Lines: []*trawlv1.LineMatch{{LineNumber: 1, Text: bytes.Repeat([]byte("x"), 1<<20)}}})
	}
	return shardtest.Answer(r)
}

// pipes is a network whose connections hold nothing that has not been read yet.
// Those of httptest hold any amount.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	conn, ok := <-p
	if !ok {
		return nil, net.ErrClosed
	}
	return conn, nil
}

func (p pipes) Close() error   { close(p); return nil }
func (p pipes) Addr() net.Addr { return &net.UnixAddr{Net: "pipe"} }

func (p pipes) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	p <- server
	return client, nil
}

// newPipedServer returns a client for a query server that runs at most three
// searches at once.
func newPipedServer(t *testing.T, network *shardtest.Network) *http.Client {
	backend, registry := newCluster(t, network, "a:1")
	server := &http.Server{WriteTimeout: 10 * time.Minute, Handler: httpapi.New(httpapi.Config{Backend: backend, Registry: registry,
		DefaultTimeout: 10 * time.Second, MaxTimeout: 10 * time.Second, MaxConcurrent: 3, MaxLarge: 1})}
	p := make(pipes)
	go server.Serve(p)
	transport := &http.Transport{DialContext: p.dial, DisableCompression: true}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		server.Close()
	})
	return &http.Client{Transport: transport}
}

// Over real connections, because it depends on how much of an answer they take.
func TestClientsThatDoNotReadKeepNobodyOut(t *testing.T) {
	for _, kind := range []string{"", "&files=1000&lines=1000"} {
		t.Run("search"+kind, func(t *testing.T) {
			const slots = 4
			network := shardtest.NewNetwork(t)
			network.Start("a:1", nil, longAnswer(5))
			backend, registry := newCluster(t, network, "a:1")
			server := httptest.NewServer(httpapi.New(httpapi.Config{Backend: backend, Registry: registry,
				DefaultTimeout: 10 * time.Second, MaxTimeout: 10 * time.Second, MaxConcurrent: slots, MaxLarge: slots}))
			defer server.Close()
			for range slots {
				conn, err := net.Dial("tcp", server.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				fmt.Fprintf(conn, "GET /api/search?q=x%s HTTP/1.1\r\nHost: x\r\n\r\n", kind)
				// The answer has begun, so the search is over.
				if _, err := conn.Read(make([]byte, 1)); err != nil {
					t.Fatal(err)
				}
			}
			resp, err := http.Get(server.URL + "/api/search?q=x&files=1")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status %d: %d clients that read nothing keep everybody else out", resp.StatusCode, slots)
			}
		})
	}
}

// Answers that nobody has read yet take up memory, so there is a limit to how
// many can wait without counting as running searches.
func TestUnreadAnswersAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := shardtest.NewNetwork(t)
		network.Start("a:1", nil, longAnswer(20))
		client := newPipedServer(t, network)
		var unread []*http.Response
		for {
			resp, err := client.Get("http://trawl.test/api/search?q=x")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				break
			}
			if unread = append(unread, resp); len(unread) > 100 {
				t.Fatal("there is no limit")
			}
		}
		// One of 20 MB fits into the limit of 32, and three more keep their slots.
		if len(unread) != 4 {
			t.Errorf("%d answers of 20 MB wait for their clients, want 4", len(unread))
		}
		for _, resp := range unread {
			if _, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Error(err)
			}
		}
		resp, err := client.Get("http://trawl.test/api/search?q=x")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("status %d, although every answer has been read", resp.StatusCode)
		}
	})
}

func TestSlowClients(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pause time.Duration // before each read of 64 KiB
		whole bool
	}{
		{"slow", 100 * time.Millisecond, true},
		{"stops reading", 6 * time.Second, false},
		{"reads just enough not to stop", 4 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := shardtest.NewNetwork(t)
				network.Start("a:1", nil, longAnswer(5))
				client := newPipedServer(t, network)
				resp, err := client.Get("http://trawl.test/api/search?q=x")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				start := time.Now()
				for err == nil {
					time.Sleep(tc.pause)
					_, err = io.CopyN(io.Discard, resp.Body, 64<<10)
				}
				if (err == io.EOF) != tc.whole {
					t.Errorf("ended with %v after %v", err, time.Since(start))
				}
				if took := time.Since(start); took > 40*time.Second {
					t.Errorf("the answer was in memory for %v", took)
				}
			})
		})
	}
}
