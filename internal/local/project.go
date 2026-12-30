package local

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc"
)

// longestSocketPath is what fits everywhere: macOS allows 103 bytes, Linux 107.
const longestSocketPath = 103

// Project is a git repository with a working tree. It is safe for concurrent use.
type Project struct {
	// Waiting, if not nil, is called when a search has to wait for the index, once
	// it is clear that this takes a moment.
	Waiting func()

	cfg    Config
	owner  owner
	top    string
	dir    string
	http   *http.Client
	client *api.Client
}

// Answer is what a search found in the last commit, and how the files in the
// working tree differ from that.
type Answer struct {
	*api.SearchResponse
	// Changed lists the files of which an old version was searched, and New those
	// that were not searched at all, as paths from the top directory.
	Changed []string `json:"changed,omitempty"`
	New     []string `json:"new,omitempty"`
	// NewFilesUnknown means that New lacks the files that git is not told about,
	// because finding them would have taken too long.
	NewFilesUnknown bool `json:"new_files_unknown,omitempty"`
}

// ErrNoProject means that a directory is not in a project.
var ErrNoProject = errors.New("not in a git repository with a working tree")

// Open finds the project that dir is in.
func Open(ctx context.Context, cfg Config, dir string) (*Project, error) {
	top, err := gitsrc.Top(ctx, dir)
	if err != nil {
		if ctx.Err() == nil {
			err = fmt.Errorf("%s is %w (%w)", dir, ErrNoProject, err)
		}
		return nil, err
	}
	programs, err := cfg.programs()
	if err != nil {
		return nil, err
	}
	o := owner{Top: top, Programs: programs}
	p := &Project{cfg: cfg, owner: o, top: top, dir: o.dir(cfg.Cache)}
	// The longest one that will be needed, unless the shards start a thousand times.
	socket := filepath.Join(p.dir, shardsDir, "999", "0")
	if len(socket) > longestSocketPath {
		return nil, fmt.Errorf("the path %s is too long for a socket; set TRAWL_CACHE to a directory with a shorter one", socket)
	}
	p.http = newHTTPClient(p.dir)
	p.client, err = api.NewClient("http://"+socketHost, p.http)
	return p, err
}

// Top returns the project's top directory.
func (p *Project) Top() string { return p.top }

// Close gives up the connections to the server, which stays for other searches.
func (p *Project) Close() { p.http.CloseIdleConnections() }

// Search searches the last commit. If there is no index of it yet, that is built
// first, which the query's timeout does not cover.
func (p *Project) Search(ctx context.Context, q api.Query) (*Answer, error) {
	if needsLineBreak(q) {
		return nil, errors.New("the pattern needs a line break, but it is compared with one line at a time")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends git if its answer is no longer needed
	changes := p.lookForChanges(ctx)
	for attempt := 1; ; attempt++ {
		waited, err := p.prepare(ctx)
		if err != nil {
			return nil, err
		}
		if waited { // long enough for more changes
			changes = p.lookForChanges(ctx)
		}
		// The server keeps the time. This is for one that does not answer at all.
		searching, cancel := context.WithTimeout(ctx, cmp.Or(q.Timeout, 10*time.Second)+5*time.Second)
		resp, err := p.client.Search(searching, q)
		cancel()
		if _, refused := errors.AsType[*api.Error](err); err != nil && !refused && ctx.Err() == nil && attempt < 3 {
			continue // the server may have stopped in between
		}
		if err != nil {
			return nil, err
		}
		found, unknown, err := changes()
		if err != nil {
			return nil, err
		}
		return &Answer{resp, found.Changed, found.New, unknown}, nil
	}
}

// changesLimit is how long an answer may be held up by looking for new files,
// which takes git two seconds in a project of 100,000.
const changesLimit = 100 * time.Millisecond

// lookForChanges starts looking, and returns a function that waits for the result.
func (p *Project) lookForChanges(ctx context.Context) func() (found *gitsrc.Changes, newUnknown bool, err error) {
	type result struct {
		changes *gitsrc.Changes
		err     error
	}
	look := func(ctx context.Context, untracked bool) <-chan result {
		found := make(chan result, 1)
		go func() {
			changes, err := gitsrc.FindChanges(ctx, p.top, untracked)
			found <- result{changes, err}
		}()
		return found
	}
	// Stopped at the limit, not only ignored, because it slows down the other one.
	limited, cancel := context.WithTimeout(ctx, changesLimit)
	all, tracked := look(limited, true), look(ctx, false)
	return func() (*gitsrc.Changes, bool, error) {
		defer cancel()
		if r := <-all; r.err == nil || limited.Err() == nil {
			return r.changes, false, r.err
		}
		r := <-tracked
		return r.changes, true, r.err
	}
}

// prepare makes sure that the project has a server with an index of the last
// commit, and reports whether that had to be built.
func (p *Project) prepare(ctx context.Context) (waited bool, err error) {
	if p.Waiting != nil {
		defer time.AfterFunc(500*time.Millisecond, p.Waiting).Stop()
	}
	// Also if there is a server, since its socket could be one that others made.
	if err := makePrivate(p.cfg.Cache, p.dir); err != nil {
		return false, err
	}
	var (
		started *serverProcess
		giveUp  = time.Now().Add(15 * time.Second)
		dropped int
	)
	for {
		resp, err := call(ctx, p.http, http.MethodPost, pathPrepare)
		switch {
		case err == nil:
			defer resp.Body.Close()
			if err := refusal(resp); err != nil {
				return false, err
			}
			var done prepared
			err := json.NewDecoder(resp.Body).Decode(&done)
			return done.Waited, err
		case ctx.Err() != nil:
			return false, ctx.Err()
		case !notRunning(err):
			// It went away in the middle, perhaps because it was told to stop.
			if dropped++; dropped == 3 {
				return false, fmt.Errorf("the server of %s fails: %w; see %s", p.top, err, filepath.Join(p.dir, logFile))
			}
		}

		if started != nil {
			select {
			case err := <-started.exited:
				if err != nil {
					return false, fmt.Errorf("the server of %s does not start: %s", p.top, p.lastLog(err))
				}
				// There was another one, which must be about to stop, since nobody
				// answered.
				started = nil
			default:
			}
		}
		if time.Now().After(giveUp) {
			return false, fmt.Errorf("the server of %s does not start; see %s", p.top, filepath.Join(p.dir, logFile))
		}
		if started == nil {
			if started, err = p.startServer(); err != nil {
				return false, err
			}
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// refusal returns the error that the server explains in its answer, if any.
func refusal(resp *http.Response) error {
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var body api.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error.Message == "" {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	return &body.Error
}

type serverProcess struct {
	exited chan error // gets the outcome of the process
}

// startServer starts a server that outlives this program.
func (p *Project) startServer() (*serverProcess, error) {
	if err := makePrivate(p.cfg.Cache, p.dir); err != nil {
		return nil, err
	}
	text, err := json.Marshal(p.owner)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(p.dir, projectFile), text, 0o600); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(p.dir, logFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close() // the server has its own descriptor
	cmd := exec.Command(p.cfg.Serve[0], append(p.cfg.Serve[1:len(p.cfg.Serve):len(p.cfg.Serve)], p.top)...)
	cmd.Dir = "/" // keeps no directory from being deleted or unmounted
	cmd.Stdout, cmd.Stderr = log, log
	// A session of its own, so that neither Ctrl-C nor closing the terminal ends it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &serverProcess{exited: make(chan error, 1)}
	go func() { s.exited <- cmd.Wait() }()
	return s, nil
}

// lastLog returns the last line of the log, or err if there is none.
func (p *Project) lastLog(err error) string {
	text, _ := os.ReadFile(filepath.Join(p.dir, logFile))
	lines := strings.Split(strings.TrimSpace(string(text)), "\n")
	return cmp.Or(lines[len(lines)-1], err.Error())
}

// socketHost stands for the server in URLs. The connection goes to its socket.
const socketHost = "project"

func newHTTPClient(dir string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(dir, socketFile))
		},
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     time.Minute,
	}}
}

func call(ctx context.Context, client *http.Client, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+socketHost+path, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

// notRunning reports whether a call failed because no server listens.
func notRunning(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}
