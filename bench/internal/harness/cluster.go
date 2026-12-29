package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

const (
	startTimeout = 2 * time.Minute // opening a segment reads and checks all of it
	stopTimeout  = 15 * time.Second
)

// AllowMixed is the default of --allow-mixed. No answer combines several
// generations of the index as long as every shard has one in common.
const AllowMixed = false

// ClusterConfig describes a Trawl cluster to run on this machine.
type ClusterConfig struct {
	BinDir string
	Index  string // a directory with manifest.json and segments
	LogDir string

	Replicas int // of each shard
	Workers  int // per shard process; 0 leaves it to trawl-shard

	// ReplicaArgs returns extra flags for one replica. Nil means none.
	ReplicaArgs func(shard, replica int) []string
	ServerArgs  []string
}

// Cluster is a running set of shard processes and a query server.
type Cluster struct {
	Replicas [][]*Replica // by shard, then replica
	Server   *Process
	URL      string // of the query server
	Client   *api.Client

	cfg        ClusterConfig
	addr       string // of the query server
	statusAddr string // of its metrics
}

// Replica is one shard process, which can be killed and started again on the
// same address.
type Replica struct {
	*Process
	Addr string

	start func() (*Process, error)
}

// StartCluster starts every process and waits until all shards are healthy and
// the query server is ready. The caller must Close the cluster.
func StartCluster(ctx context.Context, cfg ClusterConfig) (*Cluster, error) {
	generation, shards, err := readManifest(cfg.Index)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.LogDir, 0o755); err != nil {
		return nil, err
	}
	addrs, err := freeAddresses(len(shards)*cfg.Replicas + 2)
	if err != nil {
		return nil, err
	}
	c := &Cluster{cfg: cfg, addr: addrs[0], statusAddr: addrs[1]}
	c.URL = "http://" + c.addr
	addrs = addrs[2:]

	for shard, segment := range shards {
		var replicas []*Replica
		for i := range cfg.Replicas {
			name := fmt.Sprintf("shard-%d-%c", shard, 'a'+rune(i))
			args := []string{"--segment", segment, "--listen", addrs[0]}
			if cfg.Workers > 0 {
				args = append(args, "--workers", strconv.Itoa(cfg.Workers))
			}
			if cfg.ReplicaArgs != nil {
				args = append(args, cfg.ReplicaArgs(shard, i)...)
			}
			r := &Replica{Addr: addrs[0]}
			r.start = func() (*Process, error) {
				return StartProcess(cfg.LogDir, name, nil, filepath.Join(cfg.BinDir, "trawl-shard"), args...)
			}
			addrs = addrs[1:]
			if r.Process, err = r.start(); err != nil {
				c.Replicas = append(c.Replicas, replicas)
				c.Close()
				return nil, err
			}
			replicas = append(replicas, r)
		}
		c.Replicas = append(c.Replicas, replicas)
	}
	err = c.eachReplica(func(r *Replica) error { return r.waitHealthy(ctx) })
	if err == nil {
		c.Client, err = api.NewClient(c.URL, &http.Client{Transport: &http.Transport{
			// The default of two idle connections would make a busy client
			// open new ones all the time.
			MaxIdleConnsPerHost: 1024,
			DisableCompression:  true,
		}})
	}
	if err == nil {
		err = c.startServer(ctx, cfg.ServerArgs)
	}
	if err == nil {
		err = c.checkIndex(ctx, generation)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// checkIndex makes sure that every shard serves the given index and nothing
// else, so that no measurement is of an older one.
func (c *Cluster) checkIndex(ctx context.Context, generation string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/api/info", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/api/info answered %s", resp.Status)
	}
	var info api.InfoResponse
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return fmt.Errorf("/api/info: %w", err)
	}
	return checkInfo(info, generation, len(c.Replicas))
}

func checkInfo(info api.InfoResponse, generation string, shards int) error {
	if info.Incomplete {
		return fmt.Errorf("not every shard answered: %+v", info.Problems)
	}
	if info.Shards != shards || !slices.Equal(info.Generations, []string{generation}) {
		return fmt.Errorf("the cluster serves %d shards of index %q, not %d of %q",
			info.Shards, info.Generations, shards, generation)
	}
	return nil
}

// RestartServer replaces the query server with one that has other flags. The
// shards keep running, and with them everything they have in memory.
func (c *Cluster) RestartServer(ctx context.Context, args []string) error {
	if err := c.Server.Stop(stopTimeout); err != nil {
		return err
	}
	return c.startServer(ctx, args)
}

func (c *Cluster) startServer(ctx context.Context, extra []string) error {
	var topology []string
	for _, replicas := range c.Replicas {
		var addrs []string
		for _, r := range replicas {
			addrs = append(addrs, r.Addr)
		}
		topology = append(topology, strings.Join(addrs, ","))
	}
	args := append([]string{"--shards", strings.Join(topology, ";"), "--listen", c.addr, "--status-listen", c.statusAddr}, extra...)
	var err error
	c.Server, err = StartProcess(c.cfg.LogDir, "server", nil, filepath.Join(c.cfg.BinDir, "trawl-server"), args...)
	if err != nil {
		return err
	}
	return c.Server.waitReady(ctx, startTimeout, func(ctx context.Context) error { return getOK(ctx, "http://"+c.statusAddr+"/readyz") })
}

// Restart starts a replica that was stopped or killed and waits until it is
// healthy.
func (r *Replica) Restart(ctx context.Context) error {
	p, err := r.start()
	if err != nil {
		return err
	}
	r.Process = p
	return r.waitHealthy(ctx)
}

func (r *Replica) waitHealthy(ctx context.Context) error {
	conn, err := grpc.NewClient(r.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	health := healthpb.NewHealthClient(conn)
	return r.waitReady(ctx, startTimeout, func(ctx context.Context) error {
		// gRPC waits longer and longer between attempts to connect.
		conn.ResetConnectBackoff()
		resp, err := health.Check(ctx, &healthpb.HealthCheckRequest{})
		if err == nil && resp.Status != healthpb.HealthCheckResponse_SERVING {
			err = fmt.Errorf("health is %s", resp.Status)
		}
		return err
	})
}

// Close stops everything that is still running: the query server first, so
// that it does not report the shards as lost.
func (c *Cluster) Close() error {
	var err error
	if c.Server != nil {
		err = c.Server.Stop(stopTimeout)
	}
	return errors.Join(err, c.eachReplica(func(r *Replica) error {
		if r.Process == nil {
			return nil
		}
		return r.Stop(stopTimeout)
	}))
}

func (c *Cluster) eachReplica(fn func(*Replica) error) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for _, replicas := range c.Replicas {
		for _, r := range replicas {
			wg.Go(func() {
				if err := fn(r); err != nil {
					mu.Lock()
					defer mu.Unlock()
					errs = append(errs, err)
				}
			})
		}
	}
	wg.Wait()
	return errors.Join(errs...)
}

// readManifest returns which generation an index is, and its segment files in
// shard order.
func readManifest(index string) (generation string, segments []string, err error) {
	content, err := os.ReadFile(filepath.Join(index, "manifest.json"))
	if err != nil {
		return "", nil, fmt.Errorf("index: %w", err)
	}
	var manifest struct {
		Generation string
		Shards     []struct{ File string }
	}
	if err := json.Unmarshal(content, &manifest); err != nil {
		return "", nil, fmt.Errorf("index manifest: %w", err)
	}
	if manifest.Generation == "" || len(manifest.Shards) == 0 {
		return "", nil, fmt.Errorf("the manifest of %s names no generation or no shards", index)
	}
	for _, s := range manifest.Shards {
		segments = append(segments, filepath.Join(index, s.File))
	}
	return manifest.Generation, segments, nil
}

func getOK(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return nil
}
