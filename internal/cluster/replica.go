package cluster

import (
	"context"
	"fmt"
	"math"
	"net"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// replica is a connection to one shard server.
type replica struct {
	addr   string
	conn   *grpc.ClientConn
	shard  trawlv1.ShardServiceClient
	health healthpb.HealthClient
	state  atomic.Pointer[state] // nil until it has been asked
}

// state is what a replica said when it was last asked: what it has, or an error
// if it did not answer, is not serving, or has the wrong part of the index.
type state struct {
	info *trawlv1.InfoResponse
	err  error
}

// info returns what the replica has, or nil if that is not known.
func (r *replica) info() *trawlv1.InfoResponse {
	if st := r.state.Load(); st != nil {
		return st.info
	}
	return nil
}

type dialFunc func(ctx context.Context, addr string) (net.Conn, error)

func dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "tcp", addr)
}

func newReplica(addr string, dial dialFunc) (*replica, error) {
	// "passthrough" leaves name lookup to the dialer, which looks the name up on
	// every attempt. gRPC's own resolver remembers an answer for a while, and so
	// keeps dialing the old address of a restarted Kubernetes pod.
	conn, err := grpc.NewClient("passthrough:///"+addr,
		grpc.WithContextDialer(dial),
		// Shards are reached over a private network and serve public source code.
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// Reply size is bounded by the limits in the request. A bound here as well
		// would turn a large valid answer into an error blamed on the replica.
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(math.MaxInt32)),
		// By default gRPC waits up to two minutes between attempts to reconnect,
		// far longer than a replica takes to restart.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 3 * time.Second},
			MinConnectTimeout: 2 * time.Second,
		}),
		// Notices a machine that vanished without closing its connections. Time
		// is the shortest that gRPC allows.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 3 * time.Second}),
	)
	if err != nil {
		return nil, fmt.Errorf("replica %s: %w", addr, err)
	}
	conn.Connect() // so that the first search does not pay for it
	return &replica{
		addr:   addr,
		conn:   conn,
		shard:  trawlv1.NewShardServiceClient(conn),
		health: healthpb.NewHealthClient(conn),
	}, nil
}

// serving asks the replica's health service whether it accepts searches.
func (r *replica) serving(ctx context.Context) error {
	resp, err := r.health.Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return fmt.Errorf("%s: %w", r.addr, err)
	}
	if s := resp.GetStatus(); s != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("%s: %v", r.addr, s)
	}
	return nil
}
