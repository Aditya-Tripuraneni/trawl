// Package shardtest runs fake shard servers on an in-memory network, for tests
// of code that talks to shards. Real gRPC runs on both sides, so cancellation,
// deadlines and status codes behave as in production, yet nothing touches the
// operating system's network and everything works inside a synctest bubble.
package shardtest

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// SearchFunc is the behaviour of a fake shard.
type SearchFunc func(context.Context, *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error)

// Answer replies with resp.
func Answer(resp *trawlv1.SearchResponse) SearchFunc {
	return func(context.Context, *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
		return resp, nil
	}
}

// Fail replies with an error status.
func Fail(code codes.Code, message string) SearchFunc {
	return func(context.Context, *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
		return nil, status.Error(code, message)
	}
}

// Hang never replies, and ends when the request is cancelled or times out.
func Hang(ctx context.Context, _ *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

// Delay waits before handing over to next, unless the request ends first.
func Delay(d time.Duration, next SearchFunc) SearchFunc {
	return func(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
		select {
		case <-time.After(d):
			return next(ctx, req)
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
}

// Network connects a cluster to fake shards by address.
type Network struct {
	t testing.TB

	mu        sync.Mutex
	listeners map[string]*bufconn.Listener
	places    map[string]Identity
}

// Identity says which part of an index a shard holds: Shard, counted from 0, of
// Count.
type Identity struct{ Shard, Count uint32 }

// NewNetwork returns a network with nothing listening on it.
func NewNetwork(t testing.TB) *Network {
	return &Network{t: t, listeners: make(map[string]*bufconn.Listener), places: make(map[string]Identity)}
}

// Place makes every shard hold the part of the index that a cluster with this
// topology expects of its address, unless SetIdentity says otherwise.
func (n *Network) Place(topology [][]string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, addrs := range topology {
		for _, addr := range addrs {
			n.places[addr] = Identity{Shard: uint32(i), Count: uint32(len(topology))}
		}
	}
}

// Dial connects to the shard at addr, and fails at once if there is none, as a
// refused TCP connection would.
func (n *Network) Dial(ctx context.Context, addr string) (net.Conn, error) {
	n.mu.Lock()
	l := n.listeners[addr]
	n.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("dial %s: connection refused", addr)
	}
	return l.DialContext(ctx)
}

// Shard is one running fake shard server.
type Shard struct {
	trawlv1.UnimplementedShardServiceServer

	network *Network
	addr    string
	server  *grpc.Server
	health  *health.Server
	holds   atomic.Pointer[Identity] // nil means what the network expects
	calls   atomic.Int64
	looks   atomic.Int64

	mu                sync.Mutex
	current, previous *index // previous is nil if there is none
}

// index is one generation as a shard serves it.
type index struct {
	info   *trawlv1.InfoResponse
	search SearchFunc
}

// Start runs a shard at addr until Stop is called or the test ends. Without info
// it does not say what it has, and answers whatever generation is asked for.
func (n *Network) Start(addr string, info *trawlv1.InfoResponse, search SearchFunc) *Shard {
	s := &Shard{
		network: n,
		addr:    addr,
		server:  grpc.NewServer(),
		health:  health.NewServer(),
		current: &index{info, search},
	}
	trawlv1.RegisterShardServiceServer(s.server, s)
	healthpb.RegisterHealthServer(s.server, s.health)

	const bufferSize = 64 << 10
	l := bufconn.Listen(bufferSize)
	n.mu.Lock()
	n.listeners[addr] = l
	n.mu.Unlock()

	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := s.server.Serve(l); err != nil {
			n.t.Errorf("shard %s: %v", addr, err)
		}
	}()
	n.t.Cleanup(func() {
		s.Stop()
		<-served
	})
	return s
}

// Stop kills the shard: open requests fail and new connections are refused.
func (s *Shard) Stop() {
	s.network.mu.Lock()
	delete(s.network.listeners, s.addr)
	s.network.mu.Unlock()
	s.server.Stop()
}

// SetSearch changes how the shard answers from its current index, from the next
// request on.
func (s *Shard) SetSearch(search SearchFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = &index{s.current.info, search}
}

// SetIndex gives the shard a new index and keeps the current one as the
// previous, as SIGHUP does.
func (s *Shard) SetIndex(info *trawlv1.InfoResponse, search SearchFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current, s.previous = &index{info, search}, s.current
}

func (s *Shard) indexes() (current, previous *index) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.previous
}

// pick returns the index that a request is for.
func (s *Shard) pick(req *trawlv1.SearchRequest) (*index, error) {
	current, previous := s.indexes()
	switch {
	case req.Generation == nil, current.info == nil, current.info.Generation == *req.Generation:
		return current, nil
	case previous != nil && previous.info.Generation == *req.Generation:
		return previous, nil
	}
	return nil, status.Error(codes.NotFound, "no such generation")
}

// SetIdentity makes the shard hold another part of the index, as if it had been
// given the wrong file.
func (s *Shard) SetIdentity(id Identity) { s.holds.Store(&id) }

func (s *Shard) identity() Identity {
	if id := s.holds.Load(); id != nil {
		return *id
	}
	s.network.mu.Lock()
	defer s.network.mu.Unlock()
	return s.network.places[s.addr]
}

// SetServing changes what the shard's health service reports.
func (s *Shard) SetServing(serving bool) {
	state := healthpb.HealthCheckResponse_NOT_SERVING
	if serving {
		state = healthpb.HealthCheckResponse_SERVING
	}
	s.health.SetServingStatus("", state)
}

// Calls returns how many searches have reached the shard.
func (s *Shard) Calls() int { return int(s.calls.Load()) }

// Looks returns how often the shard was asked what it has.
func (s *Shard) Looks() int { return int(s.looks.Load()) }

// Search implements the shard service.
func (s *Shard) Search(ctx context.Context, req *trawlv1.SearchRequest) (*trawlv1.SearchResponse, error) {
	s.calls.Add(1)
	id := s.identity()
	index, err := s.pick(req)
	if err != nil {
		return nil, err
	}
	resp, err := index.search(ctx, req)
	if err != nil {
		return nil, err
	}
	resp = proto.CloneOf(resp) // the same one may answer several searches at once
	resp.Shard, resp.ShardCount = id.Shard, id.Count
	return resp, nil
}

// Info implements the shard service.
func (s *Shard) Info(context.Context, *trawlv1.InfoRequest) (*trawlv1.InfoResponse, error) {
	s.looks.Add(1)
	current, previous := s.indexes()
	if current.info == nil {
		return nil, status.Error(codes.Unavailable, "no info")
	}
	id := s.identity()
	resp := proto.CloneOf(current.info)
	resp.Generations = []string{current.info.Generation}
	if previous != nil {
		resp.Generations = append(resp.Generations, previous.info.Generation)
	}
	resp.Shard, resp.ShardCount = id.Shard, id.Count
	return resp, nil
}
