package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc"
	"github.com/Aditya-Tripuraneni/trawl/internal/httpapi"
	"github.com/Aditya-Tripuraneni/trawl/internal/ingest"
)

// Besides searches, which work as on any trawl-server, a project's server
// understands these.
const (
	pathPrepare = "/prepare" // make sure that the last commit is what will be searched
	pathState   = "/state"
	pathStop    = "/stop"
)

// maxFileBytes leaves out larger files, as trawl-ingest does by default.
const maxFileBytes = 8 << 20

// prepared answers pathPrepare.
type prepared struct {
	Waited bool `json:"waited"` // for an index
}

// state answers pathState.
type state struct {
	PID int `json:"pid"`
}

// server answers the searches of one project.
type server struct {
	cfg Config
	top string
	dir string
	log *slog.Logger
	ctx context.Context // ends when the server stops, not when a client leaves

	updating sync.Mutex // held while the index is built and its servers start
	starts   int        // how often shards have been started

	// Held for reading during a search, so that the shards it uses stay.
	mu  sync.RWMutex
	now *shards // nil until the first index is ready
}

// Serve runs the server for the project at top until ctx is done, a client asks it
// to stop, or no search has come for cfg.Idle. If the project has a server already,
// it returns at once.
func Serve(ctx context.Context, top string, cfg Config) error {
	programs, err := cfg.programs()
	if err != nil {
		return err
	}
	dir := owner{Top: top, Programs: programs}.dir(cfg.Cache)
	lock, err := tryLock(dir)
	if lock == nil {
		return err
	}
	defer lock.Close()
	now := time.Now()
	if err := os.Chtimes(lock.Name(), now, now); err != nil {
		return err
	}
	// Only now is it sure that no other server uses these.
	leftovers, err := filepath.Glob(filepath.Join(dir, indexDir, ".*")) // of builds that were cut off
	if err != nil {
		return err
	}
	for _, path := range append(leftovers, filepath.Join(dir, socketFile), filepath.Join(dir, shardsDir)) {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	if err := os.Truncate(filepath.Join(dir, logFile), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	s := &server{cfg: cfg, top: top, dir: dir, log: log, ctx: ctx}
	busy := &activity{idle: cfg.Idle, stop: stop}
	busy.begin()
	busy.end()

	listener, err := net.Listen("unix", filepath.Join(dir, socketFile))
	if err != nil {
		return err
	}
	// If the directory was deleted and another server has made it again, the socket
	// there is not ours.
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	httpServer := &http.Server{Handler: s.handler(busy, stop), ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	log.Info("serving", "project", top)
	go deleteUnused(cfg, programs, log)

	failed := make(chan error, 1)
	go func() { failed <- httpServer.Serve(listener) }()
	select {
	case err = <-failed:
		stop()
	case <-ctx.Done():
		grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if httpServer.Shutdown(grace) != nil {
			_ = httpServer.Close()
		}
		err = nil
	}
	s.updating.Lock() // waits for a build to notice that it is cancelled
	defer s.updating.Unlock()
	log.Info("stopping")
	return errors.Join(err, s.use(nil))
}

func (s *server) handler(busy *activity, stop func()) http.Handler {
	searches := httpapi.New(httpapi.Config{
		Backend:        s,
		Log:            s.log,
		Registry:       prometheus.NewRegistry(),
		DefaultTimeout: 10 * time.Second,
		MaxTimeout:     time.Hour, // whoever waits is the user of this machine
		MaxConcurrent:  256,
		MaxLarge:       8,
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+pathPrepare, func(w http.ResponseWriter, r *http.Request) {
		defer busy.begin().end()
		waited, err := s.prepare(r.Context())
		if err == nil {
			writeJSON(w, http.StatusOK, prepared{waited})
		} else {
			s.log.Error("no index to search", "error", err)
			writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: api.Error{Code: api.CodeInternal, Message: err.Error()}})
			if r.Context().Err() == nil && !s.usable() {
				stop() // the next search tries again
			}
		}
	})
	mux.HandleFunc("GET "+pathState, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, state{PID: os.Getpid()})
	})
	mux.HandleFunc("POST "+pathStop, func(http.ResponseWriter, *http.Request) { stop() })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		defer busy.begin().end()
		searches.ServeHTTP(w, r)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // fails only if the client is gone
}

// prepare makes sure that searches see the project's last commit, and reports
// whether that took a new index.
func (s *server) prepare(ctx context.Context) (waited bool, err error) {
	const most = 3 // builds, as a rebase can go on making commits for minutes
	for build := 1; ; build++ {
		head, err := gitsrc.Open(ctx, s.top, "HEAD")
		if err != nil {
			if some, e := gitsrc.HasCommits(ctx, s.top); e == nil && !some {
				err = fmt.Errorf("%s has no commits yet, and only committed files are searched", s.top)
			}
			return waited, err
		}
		// Also after building an index, which takes long enough for another commit.
		if s.serves(head.Hash()) || build > most {
			return waited, nil
		}
		waited = true
		// Goes on if the client gives up, so that the next one finds more done.
		updated := make(chan error, 1)
		go func() { updated <- s.update() }()
		select {
		case err := <-updated:
			if err != nil {
				return waited, err
			}
		case <-ctx.Done():
			return waited, ctx.Err()
		}
	}
}

func (s *server) serves(commit string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.now != nil && s.now.commit == commit && s.now.running()
}

// usable reports whether there is an index to search, or one is being built.
func (s *server) usable() bool {
	if !s.updating.TryLock() {
		return true
	}
	defer s.updating.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.now != nil
}

// update builds the index of the last commit, unless it exists, and changes over
// to it.
func (s *server) update() error {
	s.updating.Lock()
	defer s.updating.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	name := filepath.Base(s.top)
	if !fs.ValidPath(name) || name == "." {
		name = "project"
	}
	corpus, err := ingest.OpenCorpus(s.ctx, []ingest.Source{{Name: name, Dir: s.top, Rev: "HEAD"}}, maxFileBytes)
	if err != nil {
		return err
	}
	if s.serves(corpus.Repos()[0].Commit) {
		return nil // another client asked for the same
	}
	next, err := s.start(corpus, false)
	if err != nil && s.ctx.Err() == nil {
		// An index that was there already can be damaged.
		s.log.Warn("building the index from scratch", "error", err)
		next, err = s.start(corpus, true)
	}
	if err != nil {
		return err
	}
	if err := s.use(next); err != nil {
		s.log.Warn("stopping the servers of the old index", "error", err)
	}
	return nil
}

func (s *server) start(corpus *ingest.Corpus, force bool) (*shards, error) {
	begin := time.Now()
	index, err := ingest.Build(s.ctx, corpus, ingest.BuildOptions{
		Out:       filepath.Join(s.dir, indexDir),
		Shards:    shardCount(),
		Indexer:   s.cfg.Index,
		Force:     force,
		DeleteOld: true,
	})
	if err != nil {
		return nil, err
	}
	s.starts++
	next, err := startShards(s.ctx, s.cfg.Shard, index, filepath.Join(s.dir, shardsDir, strconv.Itoa(s.starts)), s.log)
	if err != nil {
		return nil, err
	}
	files, _ := index.Manifest.Totals()
	s.log.Info("index ready", "commit", next.commit, "files", files, "reused", index.Reused, "seconds", time.Since(begin).Seconds())
	return next, nil
}

// use gives new searches to next, and stops what they used until now once no
// search is left there.
func (s *server) use(next *shards) error {
	s.mu.Lock()
	old := s.now
	s.now = next
	s.mu.Unlock()
	if old == nil {
		return nil
	}
	return old.stop()
}

var errNotReady = errors.New("there is no index yet")

// Search, Info and Ready make server an httpapi.Backend.
func (s *server) Search(ctx context.Context, req *trawlv1.SearchRequest) (*cluster.Result, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.now == nil {
		return nil, errNotReady
	}
	return s.now.cluster.Search(ctx, req)
}

func (s *server) Info(ctx context.Context) (*cluster.Info, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.now == nil {
		return nil, errNotReady
	}
	return s.now.cluster.Info(ctx)
}

func (s *server) Ready(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.now == nil {
		return errNotReady
	}
	return s.now.cluster.Ready(ctx)
}

// activity calls stop when nothing has gone on for a while.
type activity struct {
	idle time.Duration
	stop func()

	mu    sync.Mutex
	count int // of what is going on
	timer *time.Timer
}

func (a *activity) begin() *activity {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count++
	if a.timer != nil {
		a.timer.Stop()
	}
	return a
}

func (a *activity) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.count--; a.count == 0 {
		a.timer = time.AfterFunc(a.idle, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.count == 0 {
				a.stop()
			}
		})
	}
}
