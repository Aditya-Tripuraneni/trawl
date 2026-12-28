package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

// corpusInfo describes the files being searched, and how the indexes over them
// were built.
type corpusInfo struct {
	Name         string         `json:"name"`
	Repos        []harness.Repo `json:"repos"`
	MaxFileBytes int64          `json:"max_file_bytes"`
	Files        int64          `json:"files"`
	Bytes        int64          `json:"bytes"`
	Skipped      skipped        `json:"skipped"`
	// Generation is trawl-ingest's id for the set of files, their division into
	// shards and the format.
	Generation string `json:"generation"`

	Trawl        indexInfo `json:"trawl"`
	Zoekt        indexInfo `json:"zoekt"`
	ZoektVersion string    `json:"zoekt_version"`
}

// skipped counts the files that trawl-ingest left out.
type skipped struct {
	TooLarge   int `json:"too_large"`
	Binary     int `json:"binary"`
	LongLines  int `json:"long_lines"`
	Symlinks   int `json:"symlinks"`
	Submodules int `json:"submodules"`
}

type indexInfo struct {
	Shards       int     `json:"shards"`
	BuildSeconds float64 `json:"build_seconds"`
	// Bytes is everything on disk. Both formats include a copy of the files.
	Bytes int64 `json:"bytes"`
	// Postings is the number of (trigram, chunk) pairs, and PostingBytes what
	// their lists take. Known for Trawl only.
	Postings     int64 `json:"postings,omitempty"`
	PostingBytes int64 `json:"posting_bytes,omitempty"`
}

// layout says where the prepared corpus is.
type layout struct {
	dir string
}

func (l layout) files() string { return filepath.Join(l.dir, "files") }
func (l layout) trawl() string { return filepath.Join(l.dir, "trawl") }
func (l layout) zoekt() string { return filepath.Join(l.dir, "zoekt") }
func (l layout) logs() string  { return filepath.Join(l.dir, "logs") }
func (l layout) info() string  { return filepath.Join(l.dir, "corpus.json") }

type tools struct {
	bin                       string // the directory with Trawl's programs
	rg, zoektIndex, zoektHTTP string
}

// prepare builds both indexes and exports the files that they hold, and fills in
// the rest of info, of which the name, the input and the version are given.
// Trawl's index is always built anew, because the engine may have changed. The
// export and Zoekt's index are kept from an earlier run if they are of the same
// files.
func prepare(ctx context.Context, l layout, t tools, info *corpusInfo, ingestArgs []string, shards, cores int) error {
	if err := buildTrawl(ctx, l, t, info, ingestArgs, shards); err != nil {
		return err
	}
	if old, err := readInfo(l.info()); err == nil && old.Generation == info.Generation && old.ZoektVersion == info.ZoektVersion {
		info.Zoekt = old.Zoekt
		fmt.Println("keeping the exported files and Zoekt's index from the last run")
		if err := checkExport(l, info); err != nil {
			return err
		}
	} else {
		// The description goes first: without it, nothing left behind by an
		// interrupted run is used again.
		if err := errors.Join(os.RemoveAll(l.info()), os.RemoveAll(l.zoekt())); err != nil {
			return err
		}
		if err := export(ctx, l, t, info, ingestArgs); err != nil {
			return err
		}
		if err := buildZoekt(ctx, l, t, info, cores, false); err != nil {
			return err
		}
	}
	return writeJSON(l.info(), info)
}

func buildTrawl(ctx context.Context, l layout, t tools, info *corpusInfo, ingestArgs []string, shards int) error {
	if err := os.RemoveAll(l.trawl()); err != nil {
		return err
	}
	var err error
	info.Trawl.Shards = shards
	info.Trawl.BuildSeconds, err = timed(ctx, "building Trawl's index", filepath.Join(t.bin, "trawl-ingest"),
		slices.Concat(ingestArgs, []string{"--shards", strconv.Itoa(shards), "--out", l.trawl()})...)
	if err != nil {
		return err
	}
	return inspectTrawl(ctx, l, t, info)
}

// export writes the files that Trawl has indexed to a directory, for the others.
func export(ctx context.Context, l layout, t tools, info *corpusInfo, ingestArgs []string) error {
	if err := os.RemoveAll(l.files()); err != nil {
		return err
	}
	if _, err := timed(ctx, "exporting files", filepath.Join(t.bin, "trawl-ingest"),
		slices.Concat(ingestArgs, []string{"--export", l.files()})...); err != nil {
		return err
	}
	return checkExport(l, info)
}

func checkExport(l layout, info *corpusInfo) error {
	files, bytes, err := treeSize(l.files())
	if err != nil {
		return err
	}
	if files != info.Files || bytes != info.Bytes {
		return fmt.Errorf("Trawl indexed %d files with %d bytes, but exported %d files with %d bytes",
			info.Files, info.Bytes, files, bytes)
	}
	return nil
}

// buildZoekt indexes one repository after the other. With consume it deletes the
// files of each as soon as they are indexed, which keeps the disk space low.
func buildZoekt(ctx context.Context, l layout, t tools, info *corpusInfo, cores int, consume bool) error {
	args := []string{
		"-index", l.zoekt(),
		"-parallelism", strconv.Itoa(cores), // the default is 4
		// By default Zoekt leaves out files over 2 MiB or with more than
		// 20,000 distinct trigrams. A file cannot have more trigrams than
		// bytes, so this limit is never reached.
		"-file_limit", strconv.Itoa(harness.MaxFileBytes),
		"-max_trigram_count", strconv.Itoa(harness.MaxFileBytes),
		// Symbol search is not compared, so do not spend time on it.
		"-disable_ctags",
	}
	info.Zoekt = indexInfo{}
	for _, r := range info.Repos {
		dir := filepath.Join(l.files(), r.Name)
		seconds, err := timed(ctx, "building Zoekt's index of "+r.Name, t.zoektIndex, slices.Concat(args, []string{dir})...)
		if err != nil {
			return err
		}
		info.Zoekt.BuildSeconds += seconds
		if consume {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
		}
	}
	var err error
	if info.Zoekt.Bytes, err = dirSize(l.zoekt()); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(l.zoekt(), "*.zoekt"))
	info.Zoekt.Shards = len(files)
	return err
}

// inspectTrawl fills in what Trawl's index holds and how large it is.
func inspectTrawl(ctx context.Context, l layout, t tools, info *corpusInfo) error {
	content, err := os.ReadFile(filepath.Join(l.trawl(), "current", "manifest.json"))
	if err != nil {
		return err
	}
	var manifest struct {
		Generation string
		Skipped    skipped
	}
	if err := json.Unmarshal(content, &manifest); err != nil {
		return fmt.Errorf("index manifest: %w", err)
	}
	if manifest.Generation == "" {
		return errors.New("the index manifest names no generation")
	}
	info.Generation, info.Skipped = manifest.Generation, manifest.Skipped

	stats, segments, err := harness.InspectIndex(ctx, t.bin, filepath.Join(l.trawl(), "current"))
	if err != nil {
		return err
	}
	if segments != info.Trawl.Shards {
		return fmt.Errorf("found %d segments, want %d", segments, info.Trawl.Shards)
	}
	info.Files, info.Bytes = stats.Files, stats.ContentBytes
	info.Trawl.Bytes, info.Trawl.Postings, info.Trawl.PostingBytes = stats.FileBytes, stats.Postings, stats.PostingBytes
	return nil
}

func readInfo(path string) (*corpusInfo, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info corpusInfo
	return &info, json.Unmarshal(content, &info)
}

func writeJSON(path string, v any) error {
	content, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(content, '\n'), 0o644)
}

// timed runs a program to its end and returns how many seconds it took.
func timed(ctx context.Context, what, program string, args ...string) (float64, error) {
	fmt.Printf("%s ... ", what)
	start := time.Now()
	out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	seconds := time.Since(start).Seconds()
	if err != nil {
		fmt.Println("failed")
		return 0, fmt.Errorf("%s: %w\n%s", filepath.Base(program), err, out)
	}
	fmt.Printf("%.1f s\n", seconds)
	return seconds, nil
}

func treeSize(dir string) (files, bytes int64, err error) {
	err = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New(entry.Name() + " is not a regular file")
		}
		files++
		bytes += info.Size()
		return nil
	})
	return files, bytes, err
}

func dirSize(dir string) (int64, error) {
	_, bytes, err := treeSize(dir)
	return bytes, err
}
