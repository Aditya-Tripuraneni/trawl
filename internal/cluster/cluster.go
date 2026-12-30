// Package cluster searches an index that is split into shards, each served by
// several replicas. It sends a search to one replica of every shard, works
// around replicas that are slow or broken, and merges the answers.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"unicode/utf8"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// The protocol's rules for SearchRequest.max_files.
const (
	defaultFileLimit = 50
	highestFileLimit = 1000
)

// Cluster is a set of shards. It is safe for concurrent use.
type Cluster struct {
	shards []*shard
	log    *slog.Logger

	stopWatching context.CancelFunc
	watchers     sync.WaitGroup // one per replica
	looked       chan struct{}  // closed once every replica has been asked what it has

	mu    sync.Mutex
	inUse choice // the generation that searches use; see choose
}

// New connects to the replicas in cfg. Connections are made in the background,
// so replicas that are down do not stop the cluster from starting.
func New(cfg Config) (*Cluster, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("cluster config: %w", err)
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Dial == nil {
		cfg.Dial = dialTCP
	}
	m := newMetrics(cfg.Metrics)
	ctx, cancel := context.WithCancel(context.Background())
	c := &Cluster{log: cfg.Log, stopWatching: cancel, looked: make(chan struct{})}
	for i, addrs := range cfg.Shards {
		s := newShard(i, len(addrs), &cfg, m)
		c.shards = append(c.shards, s)
		for _, addr := range addrs {
			r, err := newReplica(addr, cfg.Dial)
			if err != nil {
				return nil, errors.Join(err, c.Close())
			}
			s.replicas = append(s.replicas, r)
		}
	}
	c.watch(ctx, cfg.WatchInterval)
	return c, nil
}

// Close closes all connections. Searches still running fail.
func (c *Cluster) Close() error {
	c.stopWatching()
	c.watchers.Wait()
	var errs []error
	for _, s := range c.shards {
		for _, r := range s.replicas {
			if err := r.conn.Close(); err != nil {
				errs = append(errs, fmt.Errorf("closing %s: %w", r.addr, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Search runs req on every shard and merges the answers. They are from the same
// generation of the index, unless none is on every shard. Then the shards that
// differ are among Result.Problems with ErrMixedGenerations.
//
// If only some shards answer before the deadline of ctx, it returns what they
// found and lists the others in Result.Problems. If none does, the error is an
// UnavailableError. A query that can never work gives an InvalidQueryError, and
// a cancelled ctx gives its error.
func (c *Cluster) Search(ctx context.Context, req *trawlv1.SearchRequest) (*Result, error) {
	if err := validateQuery(req); err != nil {
		return nil, err
	}
	// One shard's verdict that the query is invalid settles the matter for all.
	searchCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	answers := c.searchOneGeneration(searchCtx, func(s *shard, want choice) answer[*trawlv1.SearchResponse] {
		resp, err := s.search(searchCtx, req, want)
		if invalid, ok := errors.AsType[*InvalidQueryError](err); ok {
			cancel(invalid)
		}
		return answer[*trawlv1.SearchResponse]{resp, err}
	})
	if invalid, ok := errors.AsType[*InvalidQueryError](context.Cause(searchCtx)); ok {
		return nil, invalid
	}
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return nil, err
	}

	limit := int(min(req.MaxFiles, highestFileLimit))
	if limit == 0 {
		limit = defaultFileLimit
	}
	result := merge(answers, limit)
	if !slices.ContainsFunc(answers, func(a answer[*trawlv1.SearchResponse]) bool { return a.err == nil }) {
		return nil, &UnavailableError{Problems: result.Problems}
	}
	return result, nil
}

// validateQuery catches queries that must not be sent. An empty pattern would
// match every line of every file. Text that is not UTF-8 cannot be encoded in a
// protobuf string, and gRPC would report that as an internal error, which would
// look like the replica's fault.
func validateQuery(req *trawlv1.SearchRequest) error {
	if req.Pattern == "" {
		return &InvalidQueryError{Reason: "the pattern is empty"}
	}
	for _, f := range []struct{ name, value string }{
		{"pattern", req.Pattern},
		{"repository filter", req.RepoFilter},
		{"file filter", req.PathFilter},
	} {
		if !utf8.ValidString(f.value) {
			return &InvalidQueryError{Reason: "the " + f.name + " is not valid UTF-8"}
		}
	}
	return nil
}

// eachShard calls f for all shards at once and waits for the calls to return.
func (c *Cluster) eachShard(f func(i int, s *shard)) {
	var wg sync.WaitGroup
	for i, s := range c.shards {
		wg.Go(func() { f(i, s) })
	}
	wg.Wait()
}
