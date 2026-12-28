// Command trawl-server answers code searches over HTTP by asking the shard
// servers and merging what they find.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
	"github.com/Aditya-Tripuraneni/trawl/internal/httpapi"
)

type options struct {
	listen        string
	statusListen  string
	cluster       cluster.Config
	timeout       time.Duration
	maxTimeout    time.Duration
	maxConcurrent int
	shutdownGrace time.Duration
	logLevel      slog.Level
}

func main() {
	opts, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trawl-server:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: opts.logLevel}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once
	if err := run(ctx, opts, log); err != nil {
		log.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func parseFlags(args []string) (*options, error) {
	opts := &options{cluster: cluster.DefaultConfig(nil)}
	c := &opts.cluster
	fs := flag.NewFlagSet("trawl-server", flag.ContinueOnError)
	fs.StringVar(&opts.listen, "listen", "127.0.0.1:8080", "`address` to serve HTTP on; use :8080 to accept connections from other machines")
	fs.StringVar(&opts.statusListen, "status-listen", "", "another `address` for /metrics and /readyz, which name the shard servers and are not for users; empty for none")
	fs.Func("shards", "shard servers to search, as `host:port` with \",\" between replicas of a shard and \";\" between shards", func(s string) (err error) {
		c.Shards, err = cluster.ParseTopology(s)
		return err
	})
	fs.DurationVar(&opts.timeout, "timeout", 10*time.Second, "how long a search may take if it does not say")
	fs.DurationVar(&opts.maxTimeout, "max-timeout", 30*time.Second, "the longest that a search can ask for")
	fs.IntVar(&opts.maxConcurrent, "max-concurrent", 256, "searches running at once; more are refused")
	fs.Float64Var(&c.Backup.Budget, "backup-budget", c.Backup.Budget, "backup requests to slow replicas, at most this `fraction` of searches plus two a second for each shard; 0 turns them off")
	fs.Float64Var(&c.Backup.Percentile, "backup-percentile", c.Backup.Percentile, "send a backup once a search takes longer than this `fraction` of recent ones")
	fs.DurationVar(&c.Backup.MinDelay, "backup-min-delay", c.Backup.MinDelay, "never send a backup sooner than this")
	fs.DurationVar(&c.Backup.MaxDelay, "backup-max-delay", c.Backup.MaxDelay, "never wait longer than this; the same as -backup-min-delay for a fixed delay")
	fs.IntVar(&c.CooldownAfter, "cooldown-after", c.CooldownAfter, "failures in a row after which a replica is avoided")
	fs.DurationVar(&c.Cooldown, "cooldown", c.Cooldown, "how long to avoid it before trying again")
	fs.DurationVar(&opts.shutdownGrace, "shutdown-grace", 15*time.Second, "time for running searches to finish on SIGINT or SIGTERM")
	fs.TextVar(&opts.logLevel, "log-level", slog.LevelInfo, "debug, info, warn or error")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case fs.NArg() > 0:
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case c.Shards == nil:
		return nil, errors.New("-shards is required, for example -shards 'host1:9000,host2:9000;host1:9001,host2:9001'")
	case opts.timeout <= 0 || opts.maxTimeout < opts.timeout:
		return nil, fmt.Errorf("-timeout %v must be positive and at most -max-timeout %v", opts.timeout, opts.maxTimeout)
	case opts.maxConcurrent < 1:
		return nil, errors.New("-max-concurrent must be at least 1")
	}
	return opts, nil
}

func run(ctx context.Context, opts *options, log *slog.Logger) (err error) {
	// Counts as part of the heap, but takes no memory because nothing touches it.
	// The server itself holds on to so little that Go would collect garbage
	// every 4 MB: hundreds of times a second under load.
	heapFloor := make([]byte, 16<<20)
	defer runtime.KeepAlive(heapFloor)

	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	opts.cluster.Metrics = registry
	opts.cluster.Log = log
	shards, err := cluster.New(opts.cluster)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, shards.Close()) }()

	server := &http.Server{
		Handler: httpapi.New(httpapi.Config{
			Backend:        shards,
			Log:            log,
			Registry:       registry,
			DefaultTimeout: opts.timeout,
			MaxTimeout:     opts.maxTimeout,
			MaxConcurrent:  opts.maxConcurrent,
			MaxLarge:       maxLarge(len(opts.cluster.Shards)),
		}),
		ReadTimeout:    10 * time.Second,                 // there are no request bodies to wait for
		WriteTimeout:   opts.maxTimeout + 15*time.Second, // more than any search; sending its answer has its own limit
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10, // fits the longest pattern and filters, percent-encoded
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	listener, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	if opts.statusListen != "" {
		status := &http.Server{
			Handler:      httpapi.NewStatus(shards, registry, log),
			ReadTimeout:  10 * time.Second,
			WriteTimeout: 10 * time.Second,
			ErrorLog:     server.ErrorLog,
		}
		statusListener, err := net.Listen("tcp", opts.statusListen)
		if err != nil {
			return errors.Join(fmt.Errorf("-status-listen: %w", err), listener.Close())
		}
		log.Info("serving the status", "url", "http://"+statusListener.Addr().String()+"/metrics")
		defer status.Close()
		go func() {
			if err := status.Serve(statusListener); !errors.Is(err, http.ErrServerClosed) {
				log.Error("the status is no longer served", "error", err)
			}
		}()
	}
	log.Info("serving", "url", "http://"+listener.Addr().String(), "shards", len(opts.cluster.Shards))
	if err := serve(ctx, server, listener, opts.shutdownGrace); err != nil {
		return err
	}
	log.Info("stopped by a signal; every request was answered")
	return nil
}

// maxLarge returns how many searches with large answers may run at once. A shard
// sends about 2 MiB for one, which take some 8 MiB on their way through this
// server. All of them together get 256 MiB, half of what the server is given in
// deploy/k8s.
func maxLarge(shards int) int { return max(1, 256/(8*shards)) }

// serve runs the server until ctx is done, then stops accepting connections and
// gives running requests the grace period to finish.
func serve(ctx context.Context, server *http.Server, listener net.Listener, grace time.Duration) error {
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close() // cancels the requests that are left
		return fmt.Errorf("cut off requests that were still running after %v: %w", grace, err)
	}
	return nil
}
