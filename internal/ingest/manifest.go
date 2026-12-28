package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// formatVersion covers the layout of a generation directory, the rules for which
// files are left out, the assignment of files to shards, and the segment
// format. Raising it gives every generation a new id, so that directories
// written by an older version are not reused.
const formatVersion = 4

const manifestFile = "manifest.json"

// Manifest describes a generation: one complete, immutable build of an index.
type Manifest struct {
	FormatVersion int       `json:"format_version"`
	Generation    string    `json:"generation"`
	CreatedAt     time.Time `json:"created_at"`
	ShardCount    int       `json:"shard_count"`
	MaxFileBytes  int64     `json:"max_file_bytes"`
	Repos         []Repo    `json:"repos"`
	Shards        []Shard   `json:"shards"`
	Skipped       Skipped   `json:"skipped"`
}

// Shard describes one segment file and the source files it covers.
type Shard struct {
	File  string `json:"file"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"` // of file contents
	// SegmentBytes is the size of the segment file.
	SegmentBytes int64 `json:"segment_bytes"`
}

// Totals adds up the files and content bytes of all shards.
func (m *Manifest) Totals() (files int, bytes int64) {
	for _, shard := range m.Shards {
		files += shard.Files
		bytes += shard.Bytes
	}
	return files, bytes
}

// generation returns an id that is the same exactly when the index would be:
// it covers everything that decides which files go into which shard.
func (c *Corpus) generation(shards int) string {
	h := sha256.New()
	fmt.Fprintf(h, "format %d\nshards %d\nmax file bytes %d\n", formatVersion, shards, c.maxFileBytes)
	for _, r := range c.repos {
		fmt.Fprintf(h, "repo %q %s\n", r.Name, r.Commit)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// isGeneration reports whether a name could be one that Corpus.generation returns.
func isGeneration(name string) bool {
	return len(name) == 16 && strings.Trim(name, "0123456789abcdef") == ""
}

// readGeneration returns the manifest of a finished generation, after making
// sure that none of its segments is missing or cut short. Servers check the
// content when they open a segment.
func readGeneration(dir string) (*Manifest, error) {
	m, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	for _, shard := range m.Shards {
		info, err := os.Stat(filepath.Join(dir, shard.File))
		if err != nil {
			return nil, err
		}
		if info.Size() != shard.SegmentBytes {
			return nil, fmt.Errorf("%s has %d bytes instead of %d", shard.File, info.Size(), shard.SegmentBytes)
		}
	}
	return m, nil
}

func readManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Join(dir, manifestFile), err)
	}
	return &m, nil
}

func writeManifest(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, manifestFile), append(data, '\n'), 0o644)
}
