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
	count    int // of all shards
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
		count:    len(cfg.Shards),
		balancer: b,
		backups:  cfg.Backup.Budget > 0 && size > 1,
		budget:   newBudget(cfg.Backup.Budget),
		delay:    newDelayTracker(cfg.Backup),
		metrics:  m.forShard(index, b),
		log:      cfg.Log.With("shard", index),
	}
}

// errOutrun is why requests are cancelled when a backup has answered.
var errOutrun = errors.New("another replica was asked later and answered first")

type reply struct {
	resp     *trawlv1.SearchResponse
	err      error
	isBackup bool
}

// search asks one replica, and others if it fails, is slow or has no room, and
// returns the first answer. Each replica is asked at most once. Every request
// has ended by the time search returns; that costs nothing, because gRPC gives
// up on a cancelled request at once without waiting for the replica.
func (s *shard) search(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	var requests sync.WaitGroup
	defer requests.Wait()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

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
	delay := s.delay.current()
	postponed := false // whether a backup was due but not in the budget
	var backupTimer *time.Timer
	var backupDue <-chan time.Time // nil, so never ready, when backups are off
	if s.backups {
		s.budget.earn()
		backupTimer = time.NewTimer(delay)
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
				postponed = true
			}
			// Keep asking. If the first replica hangs, giving up on a backup because
			// there was no budget for it just now would mean waiting for the deadline.
			backupTimer.Reset(delay)

		case r := <-replies:
			waiting--
			if r.err == nil {
				if r.isBackup {
					cancel(errOutrun)
					s.metrics.backupWins.Inc()
				}
				if len(failures) == 0 {
					s.delay.observe(firstTook(time.Since(start), delay, r.isBackup, postponed))
				}
				return r.resp, nil
			}
			if _, ok := errors.AsType[*InvalidQueryError](r.err); ok {
				return nil, r.err
			}
			failures = append(failures, r.err)
			if ctx.Err() == nil {
				if i, ok := s.acquireNext(tried, r.err); ok {
					s.metrics.failovers.Inc()
					send(i, false)
					if backupDue != nil {
						backupTimer.Reset(delay)
					}
				}
			}
			if waiting == 0 {
				return nil, errors.Join(failures...)
			}
		}
	}
}

// firstTook returns what a search says about how long the first replica takes,
// for the percentile that the backup delay is based on.
//
// If a backup won, all that is known is that the first replica needs longer than
// the delay, so the delay is what counts. The time until the backup answered
// would be the delay plus a whole search. If more searches than the percentile
// leaves out ended that way, the delay would become that sum, the next backups
// would answer later still, and so on up to MaxDelay.
//
// It is different if the backup had to wait for the budget. Then more searches
// want a backup than may have one, and the delay has to grow until only the
// slowest ask.
func firstTook(elapsed, delay time.Duration, backupWon, postponed bool) time.Duration {
	if backupWon && !postponed {
		return delay
	}
	return elapsed
}

// acquireNext picks the replica to ask after one has failed with err. If that
// one merely had no room, the others are likely to be full as well, and asking
// them all would multiply the requests just when there are too many. So this
// takes from the same budget as backups do.
func (s *shard) acquireNext(tried []bool, err error) (replica int, ok bool) {
	busy := errors.Is(err, ErrBusy)
	i, ok := s.balancer.acquire(tried, !busy)
	if ok && busy && !(s.backups && s.budget.spend()) {
		s.balancer.release(i, abandoned)
		return 0, false
	}
	return i, ok
}

// searchReplica sends the request to one replica already acquired from the
// balancer, and settles the outcome with it.
func (s *shard) searchReplica(ctx context.Context, i int, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	start := time.Now()
	resp, err := s.replicas[i].shard.Search(ctx, withTimeBudget(ctx, req))
	elapsed := time.Since(start)
	if err == nil {
		s.metrics.latency.WithLabelValues(s.replicas[i].addr).Observe(elapsed.Seconds())
		err = s.checkIdentity(resp)
	}
	return resp, s.settle(ctx, i, err, elapsed)
}

// checkIdentity returns an error if a response is about another part of the
// index than this shard. Which generation it is from does not matter: a file's
// shard depends only on its name and the number of shards.
func (s *shard) checkIdentity(resp interface {
	GetShard() uint32
	GetShardCount() uint32
}) error {
	shard, count := resp.GetShard(), resp.GetShardCount()
	if uint64(shard) == uint64(s.index) && uint64(count) == uint64(s.count) {
		return nil
	}
	return fmt.Errorf("%w: it has shard %d of %d, counting from 0, and is listed as shard %d of %d",
		ErrWrongShard, shard, count, s.index, s.count)
}

// settle releases a replica after a request and translates the request's error.
func (s *shard) settle(ctx context.Context, i int, err error, elapsed time.Duration) error {
	r := s.replicas[i]
	code := status.Code(err)
	o := failed
	switch {
	case err == nil, code == codes.InvalidArgument:
		o = succeeded // refusing a bad query is what a healthy replica does
	case errors.Is(context.Cause(ctx), errOutrun):
		o, err = outrun, errOutrun
	case errors.Is(ctx.Err(), context.Canceled),
		code == codes.DeadlineExceeded && elapsed < fairChance:
		o = abandoned
	case code == codes.ResourceExhausted:
		o = refused
	}
	entered, left := s.balancer.release(i, o)
	if entered {
		s.log.Warn("replica keeps failing; avoiding it for now", "replica", r.addr, "error", err)
	}
	if left {
		s.log.Info("replica is back", "replica", r.addr)
	}
	if o == failed || o == refused {
		label := code.String()
		if errors.Is(err, ErrWrongShard) {
			label = "WrongShard"
		}
		s.metrics.errors.WithLabelValues(r.addr, label).Inc()
	}

	switch {
	case err == nil:
		return nil
	case code == codes.InvalidArgument:
		return &InvalidQueryError{Reason: status.Convert(err).Message()}
	case code == codes.DeadlineExceeded:
		return fmt.Errorf("%s: %w", r.addr, context.DeadlineExceeded)
	case code == codes.ResourceExhausted:
		return fmt.Errorf("%s: %w", r.addr, ErrBusy)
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
		if err == nil {
			err = s.checkIdentity(resp)
		}
		if err = s.settle(ctx, i, err, time.Since(start)); err == nil {
			return resp, nil
		}
		failures = append(failures, err)
	}
}

// serving asks a replica whether it accepts searches, and for the right shard.
func (s *shard) serving(ctx context.Context, r *replica) error {
	if err := r.serving(ctx); err != nil {
		return err
	}
	resp, err := r.shard.Info(ctx, &trawlv1.InfoRequest{})
	if err == nil {
		err = s.checkIdentity(resp)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", r.addr, err)
	}
	return nil
}

// ready returns nil as soon as one replica says that it is serving this shard.
func (s *shard) ready(ctx context.Context) error {
	var checks sync.WaitGroup
	defer checks.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan error, len(s.replicas))
	for _, r := range s.replicas {
		checks.Go(func() { results <- s.serving(ctx, r) })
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
