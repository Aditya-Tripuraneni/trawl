package ingest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

// realProgram finds a C++ program in the places where the Makefile puts it.
func realProgram(t *testing.T, name string) string {
	t.Helper()
	for _, dir := range []string{"bin", "build"} {
		file, err := filepath.Abs(filepath.Join("..", "..", dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); err == nil {
			return file
		}
	}
	t.Skipf("%s is not built; run `make engine` first", name)
	return ""
}

func TestBuildWithRealIndexer(t *testing.T) {
	indexer := realProgram(t, "trawl-index")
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

// realShard is a running trawl-shard.
type realShard struct {
	t      *testing.T
	cmd    *exec.Cmd
	log    *bufio.Scanner
	client trawlv1.ShardServiceClient
}

func startShard(t *testing.T, args ...string) *realShard {
	t.Helper()
	cmd := exec.Command(realProgram(t, "trawl-shard"), append(args, "--listen", "127.0.0.1:0")...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &realShard{t: t, cmd: cmd, log: bufio.NewScanner(stderr)}
	t.Cleanup(s.stop)
	_, rest, _ := strings.Cut(s.waitFor("serving "), "(port ")
	port, _, _ := strings.Cut(rest, ")")
	conn, err := grpc.NewClient("127.0.0.1:"+port, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s.client = trawlv1.NewShardServiceClient(conn)
	return s
}

// waitFor returns the next line of the log that contains the text.
func (s *realShard) waitFor(text string) string {
	s.t.Helper()
	for s.log.Scan() {
		s.t.Log(s.log.Text())
		if strings.Contains(s.log.Text(), text) {
			return s.log.Text()
		}
	}
	s.t.Fatalf("the shard ended without saying %q", text)
	return ""
}

func (s *realShard) reload(want string) {
	s.t.Helper()
	if err := s.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		s.t.Fatal(err)
	}
	s.waitFor(want)
}

func (s *realShard) stop() {
	s.cmd.Process.Kill()
	s.cmd.Wait()
}

func (s *realShard) check(generations ...string) {
	s.t.Helper()
	info, err := s.client.Info(s.t.Context(), &trawlv1.InfoRequest{})
	if err != nil {
		s.t.Fatal(err)
	}
	if !slices.Equal(info.Generations, generations) {
		s.t.Errorf("the shard offers %q, want %q", info.Generations, generations)
	}
}

// What Build leaves behind has to be what a shard needs to go along with it.
func TestShardOffersTheCurrentAndThePreviousIndex(t *testing.T) {
	opts := BuildOptions{Out: t.TempDir(), Shards: 1, Indexer: realProgram(t, "trawl-index")}
	repo := gittest.New(t)
	build := func(content string) string {
		repo.Write("file", content)
		repo.CommitAll()
		corpus := mustOpenCorpus(t, testLimit, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})
		return mustBuild(t, corpus, opts).Manifest.Generation
	}
	args := []string{
		"--segment", filepath.Join(opts.Out, "current", "shard-000.seg"),
		"--previous", filepath.Join(opts.Out, "previous", "shard-000.seg"),
	}

	first := build("one")
	shard := startShard(t, args...)
	shard.check(first)
	second := build("two")
	shard.reload("switched to")
	shard.check(second, first)
	startShard(t, args...).check(second, first)

	opts.Shards = 2
	split := build("two")
	shard.reload("keeping the old segment")
	shard.check(second, first)
	startShard(t, args...).check(split)
}
