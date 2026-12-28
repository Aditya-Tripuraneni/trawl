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
	c := &Cluster{}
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
	return c, nil
}

// Close closes all connections. Searches still running fail.
func (c *Cluster) Close() error {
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

// Search runs req on every shard and merges the answers.
//
// If only some shards answer before the deadline of ctx, it returns what they
// found and lists the others in Result.Problems. If none does, the error is an
// UnavailableError. A query that can never work gives an InvalidQueryError, and
// a cancelled ctx gives its error.
func (c *Cluster) Search(ctx context.Context, req *trawlv1.SearchRequest) (*Result, error) {
	if err := validateQuery(req); err != nil {
		return nil, err
	}
	answers := make([]answer[*trawlv1.SearchResponse], len(c.shards))
	// One shard's verdict that the query is invalid settles the matter for all.
	searchCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	c.eachShard(func(i int, s *shard) {
		resp, err := s.search(searchCtx, req)
		if invalid, ok := errors.AsType[*InvalidQueryError](err); ok {
			cancel(invalid)
		}
		answers[i] = answer[*trawlv1.SearchResponse]{resp, err}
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

// Info describes the index that the cluster serves.
type Info struct {
	Shards int
	// The sums over the shards that answered.
	Files        uint64
	ContentBytes uint64
	IndexBytes   uint64
	Generations  []string  // the distinct ones, sorted; several while the index is replaced
	Problems     []Problem // shards that did not answer
}

// Info adds up the index sizes of all shards. It fails only if no shard answers.
func (c *Cluster) Info(ctx context.Context) (*Info, error) {
	answers := make([]answer[*trawlv1.InfoResponse], len(c.shards))
	c.eachShard(func(i int, s *shard) {
		resp, err := s.info(ctx)
		answers[i] = answer[*trawlv1.InfoResponse]{resp, err}
	})
	info := &Info{Shards: len(c.shards)}
	for i, a := range answers {
		if a.err != nil {
			info.Problems = append(info.Problems, Problem{i, a.err})
			continue
		}
		info.Files += a.resp.Files
		info.ContentBytes += a.resp.ContentBytes
		info.IndexBytes += a.resp.IndexBytes
		info.Generations = append(info.Generations, a.resp.Generation)
	}
	if len(info.Problems) == len(c.shards) {
		return nil, &UnavailableError{Problems: info.Problems}
	}
	info.Generations = distinct(info.Generations)
	return info, nil
}

// Ready returns nil if every shard has at least one replica that says it is
// serving, and has the right part of the index, so that a search would get a
// complete answer.
func (c *Cluster) Ready(ctx context.Context) error {
	errs := make([]error, len(c.shards))
	c.eachShard(func(i int, s *shard) { errs[i] = s.ready(ctx) })
	return errors.Join(errs...)
}

// eachShard calls f for all shards at once and waits for the calls to return.
func (c *Cluster) eachShard(f func(i int, s *shard)) {
	var wg sync.WaitGroup
	for i, s := range c.shards {
		wg.Go(func() { f(i, s) })
	}
	wg.Wait()
}
