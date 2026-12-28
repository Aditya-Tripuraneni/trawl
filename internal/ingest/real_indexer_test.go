package ingest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

// realIndexer finds the C++ builder in the places where the Makefile puts it.
func realIndexer(t *testing.T) string {
	t.Helper()
	for _, dir := range []string{"bin", "build"} {
		file, err := filepath.Abs(filepath.Join("..", "..", dir, "trawl-index"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); err == nil {
			return file
		}
	}
	t.Skip("trawl-index is not built; run `make engine` first")
	return ""
}

func TestBuildWithRealIndexer(t *testing.T) {
	indexer := realIndexer(t)
	files := map[string]string{
		"main.c":           "int main(void) { return 0; }\n",
		"no newline":       "last line without an end",
		"empty":            "",
		"latin1.txt":       "caf\xe9 au lait\n",
		"name\xff\n":       "path that is not UTF-8\n",
		"big/generated.go": strings.Repeat("var x = 1\n", 200_000),
	}
	repo := gittest.New(t)
	for path, content := range files {
		repo.Stage(gittest.Regular, path, content)
	}
	repo.Stage(gittest.Regular, "image.png", "binary\x00content")
	repo.CommitIndex()
	corpus := mustOpenCorpus(t, 8<<20, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})

	first := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 3, Indexer: indexer})
	second := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 3, Indexer: indexer})
	if got, _ := first.Manifest.Totals(); got != len(files) {
		t.Errorf("indexed %d files, want %d", got, len(files))
	}
	var segments [][]byte
	for _, shard := range first.Manifest.Shards {
		segment, err := os.ReadFile(filepath.Join(first.Dir, shard.File))
		if err != nil {
			t.Fatal(err)
		}
		again, err := os.ReadFile(filepath.Join(second.Dir, shard.File))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(segment, again) {
			t.Errorf("%s differs between two builds of the same input", shard.File)
		}
		segments = append(segments, segment)
	}
	for i, shard := range first.Manifest.Shards {
		description, err := exec.Command(indexer, "--inspect", filepath.Join(first.Dir, shard.File)).Output()
		if err != nil {
			t.Fatal(err)
		}
		type identity struct {
			Generation string
			Shard      int
			ShardCount int `json:"shard_count"`
		}
		var got identity
		if err := json.Unmarshal(description, &got); err != nil {
			t.Fatal(err)
		}
		if want := (identity{first.Manifest.Generation, i, 3}); got != want {
			t.Errorf("%s says it is %+v, want %+v", shard.File, got, want)
		}
	}
	// Segments keep file contents as they are, so each must be in its shard.
	for path, content := range files {
		if !bytes.Contains(segments[shardOf("r", []byte(path), 3)], []byte(content)) {
			t.Errorf("the content of %q is not in its shard", path)
		}
	}
	for i, segment := range segments {
		if bytes.Contains(segment, []byte("binary\x00content")) {
			t.Errorf("shard %d contains a binary file", i)
		}
	}
}
