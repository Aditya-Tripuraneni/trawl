// Package ingest turns the files of git repositories into a sharded index.
//
// It picks the files worth searching, assigns each to a shard, and feeds one
// indexer process per shard. The result is a directory that appears under its
// final name only once it is complete.
package ingest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc"
)

// largestSizeLimit keeps a Document below the 2 GiB that protobuf can encode.
const largestSizeLimit = 1 << 30

// maxLineBytes is the longest line that a file may have. The engine cannot stop
// a search in the middle of a line, so a very long one could hold up a search
// far beyond its deadline. Such files are generated: minified scripts, data.
const maxLineBytes = 256 << 10

// Source says where to find a repository and which revision to index.
type Source struct {
	Name string // how search results refer to it, such as "linux" or "golang/go"
	Dir  string
	Rev  string
}

// Repo is a repository as recorded in an index.
type Repo struct {
	Name   string `json:"name"`
	Rev    string `json:"rev"`
	Commit string `json:"commit"`
}

// Skipped counts the files left out of an index, by reason.
type Skipped struct {
	TooLarge   int `json:"too_large"`
	Binary     int `json:"binary"`
	LongLines  int `json:"long_lines"` // see maxLineBytes
	Symlinks   int `json:"symlinks"`
	Submodules int `json:"submodules"`
}

// Corpus is a fixed set of files: those worth indexing in some repositories,
// each at one commit. Building and exporting the same Corpus covers the same
// files even if a branch moves in between.
type Corpus struct {
	repos        []pinnedRepo // by name
	maxFileBytes int64
}

type pinnedRepo struct {
	Repo
	commit *gitsrc.Commit
}

// OpenCorpus resolves the revision of each source. Files larger than
// maxFileBytes are not part of the corpus.
func OpenCorpus(ctx context.Context, sources []Source, maxFileBytes int64) (*Corpus, error) {
	if len(sources) == 0 {
		return nil, errors.New("no repositories given")
	}
	if maxFileBytes < 1 || maxFileBytes > largestSizeLimit {
		return nil, fmt.Errorf("the file size limit must be between 1 and %d bytes, not %d", largestSizeLimit, maxFileBytes)
	}
	corpus := &Corpus{maxFileBytes: maxFileBytes}
	seen := map[string]bool{}
	for _, s := range sources {
		// Export uses the name as a directory, and protobuf strings must be
		// valid UTF-8. ValidPath covers both. NUL separates the name from the
		// path in shardOf.
		if !fs.ValidPath(s.Name) || s.Name == "." || strings.ContainsRune(s.Name, 0) {
			return nil, fmt.Errorf("invalid repository name %q: it must look like \"name\" or \"group/name\"", s.Name)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("two repositories are named %q", s.Name)
		}
		seen[s.Name] = true
		commit, err := gitsrc.Open(ctx, s.Dir, s.Rev)
		if err != nil {
			return nil, fmt.Errorf("repository %q: %w", s.Name, err)
		}
		corpus.repos = append(corpus.repos, pinnedRepo{Repo{s.Name, s.Rev, commit.Hash()}, commit})
	}
	// The order in which repositories are given must not affect the index.
	slices.SortFunc(corpus.repos, func(a, b pinnedRepo) int { return cmp.Compare(a.Name, b.Name) })
	return corpus, nil
}

// Repos returns the repositories, sorted by name.
func (c *Corpus) Repos() []Repo {
	repos := make([]Repo, len(c.repos))
	for i, r := range c.repos {
		repos[i] = r.Repo
	}
	return repos
}

// hasLongLine reports whether a line is longer than maxLineBytes, not counting
// its newline.
func hasLongLine(content []byte) bool {
	for len(content) > maxLineBytes {
		// Skips as many lines at once as are sure to be short enough.
		end := bytes.LastIndexByte(content[:maxLineBytes+1], '\n')
		if end < 0 {
			return true
		}
		content = content[end+1:]
	}
	return false
}

// each calls fn with every file, always in the same order. fn may keep the
// document.
func (c *Corpus) each(ctx context.Context, fn func(*trawlv1.Document) error) (Skipped, error) {
	var skipped Skipped
	for _, r := range c.repos {
		listing, err := r.commit.List(ctx)
		if err != nil {
			return skipped, fmt.Errorf("repository %q: %w", r.Name, err)
		}
		skipped.Symlinks += listing.Symlinks
		skipped.Submodules += listing.Submodules
		files := slices.DeleteFunc(listing.Files, func(f gitsrc.File) bool {
			if f.Size > c.maxFileBytes {
				skipped.TooLarge++
				return true
			}
			return false
		})
		err = r.commit.Read(ctx, files, func(f gitsrc.File, content []byte) error {
			if bytes.IndexByte(content, 0) >= 0 {
				skipped.Binary++
				return nil
			}
			if hasLongLine(content) {
				skipped.LongLines++
				return nil
			}
			return fn(&trawlv1.Document{Repo: r.Name, Path: []byte(f.Path), Content: content})
		})
		if err != nil {
			return skipped, fmt.Errorf("repository %q: %w", r.Name, err)
		}
	}
	return skipped, nil
}
