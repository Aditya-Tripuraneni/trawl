package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// fairChance is how long a replica must have had before a timeout counts as its
// failure. Otherwise callers with very short timeouts could push good replicas
// into cooldown.
const fairChance = time.Second

// shard sends requests to the replicas that serve one part of the index.
type shard struct {
	index    int
	replicas []*replica
	balancer *balancer
	backups  bool
	budget   *budget
	delay    *delayTracker
	metrics  *shardMetrics
	log      *slog.Logger
}

// newShard returns a shard with room for size replicas, which the caller adds.
func newShard(index, size int, cfg *Config, m *metrics) *shard {
	b := newBalancer(size, cfg.CooldownAfter, cfg.Cooldown)
	return &shard{
		index:    index,
		balancer: b,
		backups:  cfg.Backup.Budget > 0 && size > 1,
		budget:   newBudget(cfg.Backup.Budget),
		delay:    newDelayTracker(cfg.Backup),
		metrics:  m.forShard(index, b),
		log:      cfg.Log.With("shard", index),
	}
}

type reply struct {
	resp     *trawlv1.SearchResponse
	err      error
	isBackup bool
}

// search asks one replica, and others if it fails or is slow, and returns the
// first answer. Each replica is asked at most once. Every request has ended by
// the time search returns; that costs nothing, because gRPC gives up on a
// cancelled request at once without waiting for the replica.
func (s *shard) search(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	var requests sync.WaitGroup
	defer requests.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		tried   = make([]bool, len(s.replicas))
		replies = make(chan reply, len(s.replicas)) // never blocks a sender
		waiting = 0
	)
	send := func(i int, isBackup bool) {
		tried[i] = true
		waiting++
		requests.Go(func() {
			resp, err := s.searchReplica(ctx, i, req)
			replies <- reply{resp, err, isBackup}
		})
	}

	start := time.Now()
	first, _ := s.balancer.acquire(tried, true) // always finds one: none has been tried
	send(first, false)
	var backupTimer *time.Timer
	var backupDue <-chan time.Time // nil, so never ready, when backups are off
	if s.backups {
		s.budget.earn()
		backupTimer = time.NewTimer(s.delay.current())
		defer backupTimer.Stop()
		backupDue = backupTimer.C
	}

	var failures []error
	for {
		select {
		case <-backupDue:
			// Not as a last resort: the replica already at work is a better bet than
			// one that keeps failing.
			i, ok := s.balancer.acquire(tried, false)
			if ok && s.budget.spend() {
				s.metrics.backups.Inc()
				send(i, true)
				backupDue = nil // one backup is enough
				continue
			}
			if ok {
				s.metrics.overBudget.Inc()
				s.balancer.release(i, abandoned)
			}
			// Keep asking. If the first replica hangs, giving up on a backup because
			// there was no budget for it just now would mean waiting for the deadline.
			backupTimer.Reset(s.delay.current())

		case r := <-replies:
			waiting--
			if r.err == nil {
				if r.isBackup {
					s.metrics.backupWins.Inc()
				}
				if len(failures) == 0 {
					// When a backup won, this is less than the first replica would have
					// taken, but still more than the delay. So it falls on the right side
					// of the percentile, which is all that the percentile depends on.
					s.delay.observe(time.Since(start))
				}
				return r.resp, nil
			}
			if _, ok := errors.AsType[*InvalidQueryError](r.err); ok {
				return nil, r.err
			}
			failures = append(failures, r.err)
			if ctx.Err() == nil {
				if i, ok := s.balancer.acquire(tried, true); ok {
					s.metrics.failovers.Inc()
					send(i, false)
					if backupDue != nil {
						backupTimer.Reset(s.delay.current())
					}
				}
			}
			if waiting == 0 {
				return nil, errors.Join(failures...)
			}
		}
	}
}

// searchReplica sends the request to one replica already acquired from the
// balancer, and settles the outcome with it.
func (s *shard) searchReplica(ctx context.Context, i int, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	start := time.Now()
	resp, err := s.replicas[i].shard.Search(ctx, withTimeBudget(ctx, req))
	elapsed := time.Since(start)
	if err == nil {
		s.metrics.latency.WithLabelValues(s.replicas[i].addr).Observe(elapsed.Seconds())
	}
	return resp, s.settle(ctx, i, err, elapsed)
}

// settle releases a replica after a request and translates the request's error.
func (s *shard) settle(ctx context.Context, i int, err error, elapsed time.Duration) error {
	r := s.replicas[i]
	code := status.Code(err)
	o := failed
	switch {
	case err == nil, code == codes.InvalidArgument:
		o = succeeded // refusing a bad query is what a healthy replica does
	case errors.Is(ctx.Err(), context.Canceled),
		code == codes.DeadlineExceeded && elapsed < fairChance:
		o = abandoned
	}
	entered, left := s.balancer.release(i, o)
	if entered {
		s.log.Warn("replica keeps failing; avoiding it for now", "replica", r.addr, "error", err)
	}
	if left {
		s.log.Info("replica is back", "replica", r.addr)
	}
	if o == failed {
		s.metrics.errors.WithLabelValues(r.addr, code.String()).Inc()
	}

	switch {
	case err == nil:
		return nil
	case code == codes.InvalidArgument:
		return &InvalidQueryError{Reason: status.Convert(err).Message()}
	case code == codes.DeadlineExceeded:
		return fmt.Errorf("%s: %w", r.addr, context.DeadlineExceeded)
	default:
		return fmt.Errorf("%s: %w", r.addr, err)
	}
}

// withTimeBudget tells the replica to stop a little before the caller's
// deadline, so that a partial answer still arrives in time.
func withTimeBudget(ctx context.Context, req *trawlv1.SearchRequest) *trawlv1.SearchRequest {
	deadline, ok := ctx.Deadline()
	if !ok {
		return req
	}
	left := time.Until(deadline)
	left -= min(left/10, 100*time.Millisecond)
	ms := uint32(min(max(left.Milliseconds(), 1), math.MaxUint32)) // 0 would mean no limit
	if req.TimeBudgetMs != 0 && req.TimeBudgetMs <= ms {
		return req
	}
	req = proto.CloneOf(req)
	req.TimeBudgetMs = ms
	return req
}

// info asks the replicas one after another until one answers.
func (s *shard) info(ctx context.Context) (*trawlv1.InfoResponse, error) {
	tried := make([]bool, len(s.replicas))
	var failures []error
	for {
		i, ok := s.balancer.acquire(tried, true)
		if !ok {
			return nil, errors.Join(failures...)
		}
		tried[i] = true
		start := time.Now()
		resp, err := s.replicas[i].shard.Info(ctx, &trawlv1.InfoRequest{})
		if err = s.settle(ctx, i, err, time.Since(start)); err == nil {
			return resp, nil
		}
		failures = append(failures, err)
	}
}

// ready returns nil as soon as one replica says that it is serving.
func (s *shard) ready(ctx context.Context) error {
	var checks sync.WaitGroup
	defer checks.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan error, len(s.replicas))
	for _, r := range s.replicas {
		checks.Go(func() { results <- r.serving(ctx) })
	}
	var failures []error
	for range s.replicas {
		err := <-results
		if err == nil {
			return nil
		}
		failures = append(failures, err)
	}
	return fmt.Errorf("shard %d: %w", s.index, errors.Join(failures...))
}
