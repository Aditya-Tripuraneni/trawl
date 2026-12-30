// Command trawl-ingest builds a sharded search index from git repositories.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/ingest"
	"github.com/Aditya-Tripuraneni/trawl/internal/programs"
)

// Exit statuses other than 0 and 1.
const (
	exitUsage       = 2
	exitInterrupted = 130 // what shells report for a program ended by Ctrl-C
)

func main() {
	opts, err := parseOptions(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(usage)
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "trawl-ingest: %v\nRun trawl-ingest --help for the options.\n", err)
		os.Exit(exitUsage)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // so that a second Ctrl-C ends the program at once
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(ctx, opts, log); err != nil {
		if ctx.Err() != nil {
			log.Error("stopped", "reason", context.Cause(ctx))
			os.Exit(exitInterrupted)
		}
		log.Error("failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, opts *options, log *slog.Logger) error {
	corpus, err := ingest.OpenCorpus(ctx, opts.sources, opts.maxFileBytes)
	if err != nil {
		return err
	}
	for _, repo := range corpus.Repos() {
		log.Info("repository", "name", repo.Name, "rev", repo.Rev, "commit", repo.Commit)
	}
	if opts.export != "" {
		if err := exportCorpus(ctx, corpus, opts, log); err != nil {
			return err
		}
	}
	if opts.out != "" {
		return buildIndex(ctx, corpus, opts, log)
	}
	return nil
}

func exportCorpus(ctx context.Context, corpus *ingest.Corpus, opts *options, log *slog.Logger) error {
	start := time.Now()
	result, err := ingest.Export(ctx, corpus, opts.export)
	if err != nil {
		return err
	}
	log.Info("files exported", "dir", opts.export, "files", result.Files, "bytes", result.Bytes,
		"renamed", result.Renamed, skipped(result.Skipped), "seconds", secondsSince(start))
	return nil
}

func buildIndex(ctx context.Context, corpus *ingest.Corpus, opts *options, log *slog.Logger) error {
	indexer := opts.indexer
	if indexer == "" {
		var err error
		if indexer, err = programs.Find("trawl-index"); err != nil {
			return fmt.Errorf("%w; say where it is with --indexer", err)
		}
	}
	start := time.Now()
	result, err := ingest.Build(ctx, corpus, ingest.BuildOptions{
		Out: opts.out, Shards: opts.shards, Indexer: indexer, Force: opts.force, DeleteOld: opts.deleteOld,
	})
	if err != nil {
		return err
	}
	message := "index built"
	if result.Reused {
		message = "index already exists"
	}
	files, bytes := result.Manifest.Totals()
	log.Info(message, "dir", result.Dir, "shards", opts.shards, "files", files, "bytes", bytes,
		skipped(result.Manifest.Skipped), "seconds", secondsSince(start))
	for _, generation := range result.Deleted {
		log.Info("old index deleted", "generation", generation)
	}
	return nil
}

func skipped(s ingest.Skipped) slog.Attr {
	return slog.Group("skipped", "too_large", s.TooLarge, "binary", s.Binary,
		"long_lines", s.LongLines, "symlinks", s.Symlinks, "submodules", s.Submodules)
}

func secondsSince(start time.Time) float64 {
	return time.Since(start).Round(time.Millisecond).Seconds()
}
