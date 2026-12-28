// Command regress catches changes that make searches do more work. It counts
// what the engine does for every benchmark query instead of timing it, so the
// result is the same on every machine with NEON or AVX2, however busy, and can be
// checked in CI.
//
//	bench/fetch.sh small
//	go run ./bench/regress             compares with baseline.json
//	go run ./bench/regress --update    writes a new baseline.json
//
// A change that is meant to cost something comes with a new baseline, so that
// the cost shows in its diff.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

func main() {
	update := flag.Bool("update", false, "write the counts to the baseline instead of comparing")
	flag.Parse()
	harness.Main("regress", func(ctx context.Context) error { return run(ctx, *update) })
}

func run(ctx context.Context, update bool) error {
	root, err := harness.Root()
	if err != nil {
		return err
	}
	got, err := measure(ctx, root)
	if err != nil {
		return err
	}
	path := filepath.Join(root, "bench", "regress", "baseline.json")
	if update {
		content, err := got.encode()
		if err != nil {
			return err
		}
		fmt.Println("writing", path)
		return os.WriteFile(path, content, 0o644)
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s does not exist; write it with: go run ./bench/regress --update", path)
	}
	if err != nil {
		return err
	}
	var want baseline
	if err := json.Unmarshal(content, &want); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	worse, better := compare(&want, got)
	for _, line := range better {
		fmt.Println("better:", line)
	}
	for _, line := range worse {
		fmt.Println("WORSE: ", line)
	}
	if len(worse) > 0 {
		return fmt.Errorf("%d counts are worse than in the baseline. If that is the price of something better, "+
			"accept it with: go run ./bench/regress --update", len(worse))
	}
	fmt.Printf("%d queries: no count is more than %g%% above the baseline\n", len(got.Queries), 100*tolerance)
	if len(better) > 0 {
		fmt.Println("some are better; to keep it that way, run: go run ./bench/regress --update")
	}
	return nil
}

// measure indexes the corpus as a single shard and runs every query once.
func measure(ctx context.Context, root string) (_ *baseline, err error) {
	repos, err := harness.LoadCorpus(root, "small")
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "trawl-regress-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	bin, out := filepath.Join(root, "bin"), filepath.Join(work, "index")
	ingest := exec.CommandContext(ctx, filepath.Join(bin, "trawl-ingest"),
		append(harness.IngestArgs(root, repos), "--shards", "1", "--out", out)...)
	if log, err := ingest.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("trawl-ingest, for which bench/fetch.sh small must have run: %w\n%s", err, log)
	}
	index := filepath.Join(out, "current")
	stats, _, err := harness.InspectIndex(ctx, bin, index)
	if err != nil {
		return nil, err
	}
	b := &baseline{
		Corpus: repos,
		Index: counts{
			"files": uint64(stats.Files), "content_bytes": uint64(stats.ContentBytes),
			"index_bytes": uint64(stats.IndexBytes), "posting_bytes": uint64(stats.PostingBytes),
		},
		Queries: map[string]counts{},
	}

	cluster, err := harness.StartCluster(ctx, harness.ClusterConfig{
		BinDir: bin, Index: index, LogDir: filepath.Join(work, "logs"), Replicas: 1,
	})
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, cluster.Close()) }()
	conn, err := grpc.NewClient(cluster.Replicas[0][0].Addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	shard := trawlv1.NewShardServiceClient(conn)

	for _, file := range []string{"queries.jsonl", "queries-ripgrep.jsonl"} {
		queries, err := harness.LoadQueries(filepath.Join(root, "bench", file))
		if err != nil {
			return nil, err
		}
		for _, q := range queries {
			resp, err := shard.Search(ctx, &trawlv1.SearchRequest{
				Pattern: q.Pattern, Literal: q.Literal, CaseInsensitive: q.CaseInsensitive,
			})
			if err != nil {
				return nil, fmt.Errorf("query %s: %w", q.Name, err)
			}
			if resp.Incomplete {
				return nil, fmt.Errorf("query %s: the answer is incomplete, so its counts mean nothing", q.Name)
			}
			b.Queries[q.Name] = countsOf(resp.Stats)
		}
	}
	return b, nil
}

// countsOf returns all numbers in stats, those added later included, but for
// the time and what is the same for every query.
func countsOf(stats *trawlv1.SearchStats) counts {
	c := counts{}
	m := stats.ProtoReflect()
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		if f.Kind() != protoreflect.Uint64Kind || f.Name() == "engine_micros" || f.Name() == "files_total" {
			continue
		}
		c[string(f.Name())] = m.Get(f).Uint()
	}
	return c
}
