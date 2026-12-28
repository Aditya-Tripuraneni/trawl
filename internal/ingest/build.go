package ingest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// maxShards bounds the number of indexer processes, and keeps the names of
// segment files at three digits.
const maxShards = 1000

// currentLink is the name of the symbolic link to the generation to serve.
const currentLink = "current"

// queueLength is how many documents may wait for each indexer, so that a brief
// stall of one does not hold up the others. Source files average some 20 KB.
const queueLength = 16

// BuildOptions says how to build an index.
type BuildOptions struct {
	Out     string // directory that holds the generations
	Shards  int
	Indexer string // the trawl-index program
	Force   bool   // build even if the generation exists
}

// Result describes a finished build.
type Result struct {
	Manifest *Manifest
	Dir      string // the generation's directory
	Reused   bool   // the generation already existed
}

// Build makes sure that the index of a corpus exists in Out/<generation>, and
// points the link Out/current at it. If it fails or is cancelled, Out is as it
// was before. Older generations are kept: servers may still be using them.
func Build(ctx context.Context, corpus *Corpus, opts BuildOptions) (*Result, error) {
	if opts.Shards < 1 || opts.Shards > maxShards {
		return nil, fmt.Errorf("the shard count must be between 1 and %d, not %d", maxShards, opts.Shards)
	}
	if err := os.MkdirAll(opts.Out, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	generation := corpus.generation(opts.Shards)
	dir := filepath.Join(opts.Out, generation)

	manifest, err := readGeneration(dir)
	reused := err == nil && !opts.Force
	if !reused {
		manifest, err = buildGeneration(ctx, corpus, opts, dir)
		if err != nil {
			return nil, fmt.Errorf("build index: %w", err)
		}
	}
	if err := setCurrent(opts.Out, generation); err != nil {
		return nil, fmt.Errorf("point %s at the new index: %w", currentLink, err)
	}
	return &Result{Manifest: manifest, Dir: dir, Reused: reused}, nil
}

// buildGeneration builds an index in a temporary directory and moves it to dir.
func buildGeneration(ctx context.Context, corpus *Corpus, opts BuildOptions, dir string) (*Manifest, error) {
	temp, err := os.MkdirTemp(opts.Out, ".building-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	// MkdirTemp makes a directory that only its owner can read, which must not
	// be what ends up as the generation.
	staged := filepath.Join(temp, "index")
	if err := os.Mkdir(staged, 0o755); err != nil {
		return nil, err
	}

	shards, skipped, err := writeShards(ctx, corpus, opts, staged, filepath.Base(dir))
	if err != nil {
		return nil, err
	}
	for i, shard := range shards {
		info, err := os.Stat(filepath.Join(staged, shard.File))
		if err != nil {
			return nil, err
		}
		shards[i].SegmentBytes = info.Size()
	}
	manifest := &Manifest{
		FormatVersion: formatVersion,
		Generation:    filepath.Base(dir),
		CreatedAt:     time.Now().UTC().Truncate(time.Second),
		ShardCount:    opts.Shards,
		MaxFileBytes:  corpus.maxFileBytes,
		Repos:         corpus.Repos(),
		Shards:        shards,
		Skipped:       skipped,
	}
	if err := writeManifest(staged, manifest); err != nil {
		return nil, err
	}
	if err := publish(staged, dir, manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

// writeShards runs one indexer per shard and deals the files out to them.
func writeShards(ctx context.Context, corpus *Corpus, opts BuildOptions, dir, generation string) ([]Shard, Skipped, error) {
	// The first thing to go wrong cancels everything else, and is what the
	// caller gets to see rather than the failures that follow from it.
	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)

	shards := make([]Shard, opts.Shards)
	queues := make([]chan *trawlv1.Document, opts.Shards)
	var indexers sync.WaitGroup
	for i := range shards {
		shards[i].File = shardFile(i)
		queues[i] = make(chan *trawlv1.Document, queueLength)
		indexers.Go(func() {
			out := segment{filepath.Join(dir, shards[i].File), generation, i, opts.Shards}
			if err := runIndexer(ctx, opts.Indexer, out, queues[i]); err != nil {
				fail(fmt.Errorf("%s: %w", shards[i].File, err))
			}
		})
	}

	skipped, err := corpus.each(ctx, func(doc *trawlv1.Document) error {
		i := shardOf(doc.Repo, doc.Path, opts.Shards)
		select {
		case queues[i] <- doc:
			shards[i].Files++
			shards[i].Bytes += int64(len(doc.Content))
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	})
	if err != nil {
		// Before closing the queues, so that no indexer mistakes the documents
		// it has for all of them.
		fail(err)
	}
	for _, queue := range queues {
		close(queue)
	}
	indexers.Wait()
	return shards, skipped, context.Cause(ctx)
}

// publish moves a finished index into place.
func publish(staged, dir string, manifest *Manifest) error {
	err := os.Rename(staged, dir)
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	// A directory cannot be replaced in one step, and servers may be opening
	// this one. The new files stand for the same input as the old, so replacing
	// them one at a time leaves the index complete at every moment.
	for _, shard := range manifest.Shards {
		if err := os.Rename(filepath.Join(staged, shard.File), filepath.Join(dir, shard.File)); err != nil {
			return err
		}
	}
	return os.Rename(filepath.Join(staged, manifestFile), filepath.Join(dir, manifestFile))
}

// setCurrent points Out/current at a generation. The link is relative, so the
// directory can be moved or mounted elsewhere.
func setCurrent(out, generation string) error {
	// A link cannot be changed in place, but renaming a new one over it is
	// atomic.
	temp, err := os.MkdirTemp(out, ".current-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	link := filepath.Join(temp, currentLink)
	if err := os.Symlink(generation, link); err != nil {
		return err
	}
	return os.Rename(link, filepath.Join(out, currentLink))
}
