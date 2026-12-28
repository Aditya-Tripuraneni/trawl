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

	Trawl        indexInfo `json:"trawl"`
	Zoekt        indexInfo `json:"zoekt"`
	ZoektVersion string    `json:"zoekt_version"`
}

// sameInput reports whether an export and a Zoekt index made for one of the two
// can be used for the other.
func (c *corpusInfo) sameInput(other *corpusInfo) bool {
	return slices.Equal(c.Repos, other.Repos) && c.MaxFileBytes == other.MaxFileBytes && c.ZoektVersion == other.ZoektVersion
}

type indexInfo struct {
	Shards       int     `json:"shards"`
	BuildSeconds float64 `json:"build_seconds"`
	// Bytes is everything on disk. Both formats include a copy of the files.
	Bytes int64 `json:"bytes"`
	// Postings is the number of (trigram, file) pairs, and PostingBytes what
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

// prepare exports the corpus and builds both indexes, and fills in the rest of
// info, of which the name, the input and the version are given. The export and Zoekt's
// index are kept from an earlier run if they were made from the same input;
// Trawl's index is always built anew, because the engine may have changed.
func prepare(ctx context.Context, l layout, t tools, info *corpusInfo, ingestArgs []string, shards, cores int) error {
	ingest := filepath.Join(t.bin, "trawl-ingest")

	if old, err := readInfo(l.info()); err == nil && old.sameInput(info) {
		info.Files, info.Bytes, info.Zoekt = old.Files, old.Bytes, old.Zoekt
		fmt.Println("keeping the exported files and Zoekt's index from the last run")
	} else {
		if err := os.RemoveAll(l.dir); err != nil {
			return err
		}
		if err := os.MkdirAll(l.dir, 0o755); err != nil {
			return err
		}
		if _, err := timed(ctx, "exporting files", ingest, append(ingestArgs, "--export", l.files())...); err != nil {
			return err
		}
		if info.Files, info.Bytes, err = treeSize(l.files()); err != nil {
			return err
		}
		zoektArgs := []string{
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
		for _, r := range info.Repos {
			zoektArgs = append(zoektArgs, filepath.Join(l.files(), r.Name))
		}
		if info.Zoekt.BuildSeconds, err = timed(ctx, "building Zoekt's index", t.zoektIndex, zoektArgs...); err != nil {
			return err
		}
		if info.Zoekt.Bytes, err = dirSize(l.zoekt()); err != nil {
			return err
		}
		files, err := filepath.Glob(filepath.Join(l.zoekt(), "*.zoekt"))
		if err != nil {
			return err
		}
		info.Zoekt.Shards = len(files)
	}

	if err := os.RemoveAll(l.trawl()); err != nil {
		return err
	}
	var err error
	info.Trawl.Shards = shards
	info.Trawl.BuildSeconds, err = timed(ctx, "building Trawl's index", ingest,
		append(ingestArgs, "--shards", strconv.Itoa(shards), "--out", l.trawl())...)
	if err != nil {
		return err
	}
	if err := inspectTrawl(ctx, l, t, info); err != nil {
		return err
	}
	return writeJSON(l.info(), info)
}

// inspectTrawl fills in the size of Trawl's index and checks that it holds
// exactly the exported files.
func inspectTrawl(ctx context.Context, l layout, t tools, info *corpusInfo) error {
	segments, err := filepath.Glob(filepath.Join(l.trawl(), "current", "*.seg"))
	if err != nil {
		return err
	}
	if len(segments) != info.Trawl.Shards {
		return fmt.Errorf("found %d segments, want %d", len(segments), info.Trawl.Shards)
	}
	var files, content int64
	for _, segment := range segments {
		out, err := exec.CommandContext(ctx, filepath.Join(t.bin, "trawl-index"), "--inspect", segment).Output()
		if err != nil {
			return fmt.Errorf("inspect %s: %w", segment, err)
		}
		var stats struct {
			Files        int64 `json:"files"`
			Postings     int64 `json:"postings"`
			FileBytes    int64 `json:"file_bytes"`
			ContentBytes int64 `json:"content_bytes"`
			PostingBytes int64 `json:"posting_bytes"`
		}
		if err := json.Unmarshal(out, &stats); err != nil {
			return fmt.Errorf("inspect %s: %w", segment, err)
		}
		files += stats.Files
		content += stats.ContentBytes
		info.Trawl.Bytes += stats.FileBytes
		info.Trawl.Postings += stats.Postings
		info.Trawl.PostingBytes += stats.PostingBytes
	}
	if files != info.Files || content != info.Bytes {
		return fmt.Errorf("Trawl indexed %d files with %d bytes, but exported %d files with %d bytes",
			files, content, info.Files, info.Bytes)
	}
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
