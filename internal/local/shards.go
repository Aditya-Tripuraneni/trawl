package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/ingest"
)

// shardCount splits an index so that it is built and searched by several cores.
// More than four gain little: git then takes longer to read the files than the
// indexers need for them.
func shardCount() int { return min(4, runtime.NumCPU()) }

// startLimit is for a shard server to open its part of the index, which it reads
// once from end to end.
const startLimit = 2 * time.Minute

// shards are the shard servers for one build of the index, and the connections
// to them.
type shards struct {
	commit  string
	servers []*shardServer
	cluster *cluster.Cluster
}

// startShards returns once every shard can be searched. The sockets go into a
// directory that must not exist yet.
func startShards(ctx context.Context, program string, index *ingest.Result, sockets string, log *slog.Logger) (_ *shards, err error) {
	s := &shards{commit: index.Manifest.Repos[0].Commit}
	defer func() {
		if err != nil {
			s.stop()
		}
	}()
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return nil, err
	}
	workers := max(2, runtime.NumCPU()/len(index.Manifest.Shards))
	for i, shard := range index.Manifest.Shards {
		server, err := startShardServer(program, filepath.Join(index.Dir, shard.File), filepath.Join(sockets, strconv.Itoa(i)), workers)
		if err != nil {
			return nil, err
		}
		s.servers = append(s.servers, server)
	}

	ctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	var topology cluster.Topology
	socketOf := map[string]string{}
	for i, server := range s.servers {
		if err := server.waitUntilListening(ctx); err != nil {
			return nil, err
		}
		// Package cluster knows servers by host and port.
		address := fmt.Sprintf("shard-%d:1", i)
		topology = append(topology, []string{address})
		socketOf[address] = server.socket
	}
	config := cluster.DefaultConfig(topology)
	config.Log = log
	config.WatchInterval = 0 // a new index gets new servers
	config.Dial = func(ctx context.Context, address string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socketOf[address])
	}
	if s.cluster, err = cluster.New(config); err != nil {
		return nil, err
	}
	return s, s.cluster.Ready(ctx)
}

// running reports whether all servers still run.
func (s *shards) running() bool {
	return !slices.ContainsFunc(s.servers, func(server *shardServer) bool {
		select {
		case <-server.exited:
			return true
		default:
			return false
		}
	})
}

// stop must not be called while a search is running.
func (s *shards) stop() error {
	var errs []error
	if s.cluster != nil {
		errs = append(errs, s.cluster.Close())
	}
	for _, server := range s.servers {
		server.stdin.Close() // asks all of them to stop, before waiting for the first
	}
	for _, server := range s.servers {
		server.waitUntilGone()
	}
	return errors.Join(errs...)
}

// shardServer is a trawl-shard process.
type shardServer struct {
	cmd    *exec.Cmd
	socket string
	stdin  io.Closer     // the process stops when this is closed, which the system does if this program dies
	exited chan struct{} // closed once the process is gone
}

func startShardServer(program, segment, socket string, workers int) (*shardServer, error) {
	cmd := exec.Command(program, "--segment", segment, "--listen", "unix:"+socket,
		"--workers", strconv.Itoa(workers), "--stop-with-stdin")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &shardServer{cmd: cmd, socket: socket, stdin: stdin, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // what went wrong is in the log
		close(s.exited)
	}()
	return s, nil
}

func (s *shardServer) waitUntilListening(ctx context.Context) error {
	for {
		conn, err := new(net.Dialer).DialContext(ctx, "unix", s.socket)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-s.exited:
			return fmt.Errorf("trawl-shard stopped: %v", s.cmd.ProcessState)
		case <-ctx.Done():
			return fmt.Errorf("trawl-shard does not answer: %w", context.Cause(ctx))
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (s *shardServer) waitUntilGone() {
	select {
	case <-s.exited:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.exited
	}
}
