package ingest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

const testLimit = 1 << 20

// sampleRepo has enough files that each of a few shards gets several.
func sampleRepo(t *testing.T) *gittest.Repo {
	t.Helper()
	repo := gittest.New(t)
	for i := range 40 {
		repo.Write(fmt.Sprintf("dir%d/file%d.txt", i%3, i), strings.Repeat("x", i))
	}
	repo.Write("binary", "\x00")
	repo.CommitAll()
	return repo
}

func mustBuild(t *testing.T, corpus *Corpus, opts BuildOptions) *Result {
	t.Helper()
	result, err := Build(t.Context(), corpus, opts)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// checkCurrent checks that OUT/current names a generation.
func checkCurrent(t *testing.T, out, generation string) {
	t.Helper()
	checkLink(t, filepath.Join(out, "current"), generation)
}

func checkLink(t *testing.T, link, want string) {
	t.Helper()
	target, err := os.Readlink(link)
	if err != nil {
		t.Error(err)
	} else if target != want {
		t.Errorf("%s points at %q, want %q", filepath.Base(link), target, want)
	}
}

// checkEntries checks the names in a directory, which shows that nothing
// temporary was left behind.
func checkEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s contains %q, want %q", dir, got, want)
	}
}

func TestBuildWritesGeneration(t *testing.T) {
	repo := sampleRepo(t)
	commit := repo.Git("rev-parse", "HEAD")
	out := filepath.Join(t.TempDir(), "not", "there", "yet")
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "main"})
	start := time.Now().Add(-time.Second)
	result := mustBuild(t, corpus, BuildOptions{Out: out, Shards: 3, Indexer: useFakeIndexer(t, "ok")})

	m := result.Manifest
	if result.Reused {
		t.Error("a first build says it was reused")
	}
	if want := filepath.Join(out, m.Generation); result.Dir != want {
		t.Errorf("Dir = %s, want %s", result.Dir, want)
	}
	checkCurrent(t, out, m.Generation)
	checkEntries(t, out, "current", m.Generation)
	checkEntries(t, result.Dir, "manifest.json", "shard-000.seg", "shard-001.seg", "shard-002.seg")

	if m.FormatVersion != 4 || m.ShardCount != 3 || m.MaxFileBytes != testLimit {
		t.Errorf("unexpected manifest: %+v", m)
	}
	if m.CreatedAt.Before(start) || m.CreatedAt.After(time.Now()) {
		t.Errorf("created at %v, want about now", m.CreatedAt)
	}
	if want := []Repo{{Name: "sample", Rev: "main", Commit: commit}}; !slices.Equal(m.Repos, want) {
		t.Errorf("repos = %+v, want %+v", m.Repos, want)
	}
	if want := (Skipped{Binary: 1}); m.Skipped != want {
		t.Errorf("skipped = %+v, want %+v", m.Skipped, want)
	}
	if files, size := m.Totals(); files != 40 || size != 40*39/2 {
		t.Errorf("Totals() = %d files, %d bytes, want 40 and %d", files, size, 40*39/2)
	}

	for i, shard := range m.Shards {
		if want := fmt.Sprintf("shard-%03d.seg", i); shard.File != want {
			t.Errorf("shard %d is in %s, want %s", i, shard.File, want)
		}
		docs := readFakeSegment(t, filepath.Join(result.Dir, shard.File))
		var size int64
		for _, doc := range docs {
			size += int64(len(doc.Content))
			if got := shardOf(string(doc.Repo), doc.Path, 3); got != i {
				t.Errorf("%s is in shard %d, want %d", doc.Path, i, got)
			}
		}
		if len(docs) != shard.Files || size != shard.Bytes {
			t.Errorf("shard %d holds %d files and %d bytes, manifest says %+v", i, len(docs), size, shard)
		}
		if !slices.IsSortedFunc(docs, func(a, b fakeDoc) int { return bytes.Compare(a.Path, b.Path) }) {
			t.Errorf("shard %d is not in path order", i)
		}
	}
}

func TestManifestFormat(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	result := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 1, Indexer: useFakeIndexer(t, "ok")})

	data, err := os.ReadFile(filepath.Join(result.Dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if created, err := time.Parse(time.RFC3339, got["created_at"].(string)); err != nil || !created.Equal(result.Manifest.CreatedAt) {
		t.Errorf("created_at = %v, want %v", got["created_at"], result.Manifest.CreatedAt)
	}
	delete(got, "created_at")
	segment, err := os.Stat(filepath.Join(result.Dir, "shard-000.seg"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"format_version": 4.0,
		"generation":     result.Manifest.Generation,
		"shard_count":    1.0,
		"max_file_bytes": float64(testLimit),
		"repos": []any{map[string]any{
			"name": "sample", "rev": "HEAD", "commit": repo.Git("rev-parse", "HEAD"),
		}},
		"shards": []any{map[string]any{"file": "shard-000.seg", "files": 40.0, "bytes": 780.0, "segment_bytes": float64(segment.Size())}},
		"skipped": map[string]any{
			"too_large": 0.0, "binary": 1.0, "long_lines": 0.0, "symlinks": 0.0, "submodules": 0.0,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest is\n%v\nwant\n%v", got, want)
	}
}

// Servers often run as another user than the one that built the index.
func TestGenerationIsReadableByOthers(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	result := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 1, Indexer: useFakeIndexer(t, "ok")})

	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.Mkdir(probe, 0o755); err != nil { // subject to the same umask
		t.Fatal(err)
	}
	want, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(result.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode() != want.Mode() {
		t.Errorf("mode is %v, want %v", got.Mode(), want.Mode())
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	a, b := sampleRepo(t), gittest.New(t)
	b.Write("other.txt", "other")
	b.CommitAll()
	first := Source{Name: "a", Dir: a.Dir, Rev: "HEAD"}
	second := Source{Name: "b", Dir: b.Dir, Rev: "HEAD"}
	opts := BuildOptions{Shards: 3, Indexer: useFakeIndexer(t, "ok")}

	var results []*Result
	for _, sources := range [][]Source{{first, second}, {first, second}, {second, first}} {
		opts.Out = t.TempDir()
		results = append(results, mustBuild(t, mustOpenCorpus(t, testLimit, sources...), opts))
	}
	for _, other := range results[1:] {
		if got, want := other.Manifest.Generation, results[0].Manifest.Generation; got != want {
			t.Errorf("generation %s, want %s", got, want)
		}
		for _, shard := range results[0].Manifest.Shards {
			want, err := os.ReadFile(filepath.Join(results[0].Dir, shard.File))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(other.Dir, shard.File))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s differs between two builds of the same input", shard.File)
			}
		}
	}
}

func TestGenerationDependsOnTheInput(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "1")
	old := repo.CommitAll()
	repo.Write("a", "2")
	repo.CommitAll()
	base := mustOpenCorpus(t, 100, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})
	want := base.generation(4)

	if got := mustOpenCorpus(t, 100, Source{Name: "r", Dir: repo.Dir, Rev: "main"}).generation(4); got != want {
		t.Error("another name for the same commit changed the generation")
	}
	for name, got := range map[string]string{
		"commit":      mustOpenCorpus(t, 100, Source{Name: "r", Dir: repo.Dir, Rev: old}).generation(4),
		"name":        mustOpenCorpus(t, 100, Source{Name: "s", Dir: repo.Dir, Rev: "HEAD"}).generation(4),
		"size limit":  mustOpenCorpus(t, 101, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"}).generation(4),
		"shard count": base.generation(5),
		"repositories": mustOpenCorpus(t, 100, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"},
			Source{Name: "s", Dir: repo.Dir, Rev: "HEAD"}).generation(4),
	} {
		if got == want {
			t.Errorf("another %s gave the same generation", name)
		}
	}
}

func TestBuildReusesGeneration(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	opts := BuildOptions{Out: t.TempDir(), Shards: 2, Indexer: useFakeIndexer(t, "ok")}
	first := mustBuild(t, corpus, opts)
	opts.Shards = 3
	other := mustBuild(t, corpus, opts)
	checkCurrent(t, opts.Out, other.Manifest.Generation)

	useFakeIndexer(t, "fail at once") // it must not even be started
	opts.Shards = 2
	again := mustBuild(t, corpus, opts)
	if !again.Reused {
		t.Error("the generation was built again")
	}
	if !reflect.DeepEqual(again.Manifest, first.Manifest) {
		t.Errorf("manifest is %+v, want %+v", again.Manifest, first.Manifest)
	}
	checkCurrent(t, opts.Out, first.Manifest.Generation)
	checkEntries(t, opts.Out, "current", "previous", first.Manifest.Generation, other.Manifest.Generation)
}

// Servers that start while others still have the generation before need that one,
// too, so that all can answer from the same.
func TestBuildNamesThePreviousGeneration(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	opts := BuildOptions{Out: t.TempDir(), Indexer: useFakeIndexer(t, "ok")}
	build := func(shards int) string {
		opts.Shards = shards
		return mustBuild(t, corpus, opts).Manifest.Generation
	}
	check := func(when, current, previous string) {
		t.Helper()
		t.Log(when)
		checkLink(t, filepath.Join(opts.Out, "current"), current)
		checkLink(t, filepath.Join(opts.Out, "previous"), previous)
	}

	a := build(1)
	checkEntries(t, opts.Out, "current", a)
	b := build(2)
	check("a second index", b, a)
	build(2)
	check("the same again", b, a)
	c := build(3)
	check("a third", c, b)
	build(2)
	check("back to the second", b, c)
	checkEntries(t, opts.Out, "current", "previous", a, b, c)
}

func TestBuildDeletesOldGenerations(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	opts := BuildOptions{Out: t.TempDir(), Indexer: useFakeIndexer(t, "ok"), DeleteOld: true}
	others := []string{"lost+found", "deadbeef", "0123456789ABCDEF"}
	for _, name := range others {
		if err := os.Mkdir(filepath.Join(opts.Out, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var results []*Result
	for shards := 1; shards <= 4; shards++ {
		opts.Shards = shards
		results = append(results, mustBuild(t, corpus, opts))
	}
	generation := func(i int) string { return results[i].Manifest.Generation }
	checkEntries(t, opts.Out, append(others, "current", "previous", generation(2), generation(3))...)
	if got, want := results[3].Deleted, []string{generation(1)}; !slices.Equal(got, want) {
		t.Errorf("says it deleted %q, want %q", got, want)
	}
	if len(results[1].Deleted) != 0 {
		t.Errorf("deleted %q when there were only two", results[1].Deleted)
	}
}

func TestBuildReplacesGeneration(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	opts := BuildOptions{Out: t.TempDir(), Shards: 2, Indexer: useFakeIndexer(t, "ok")}
	first := mustBuild(t, corpus, opts)
	segment := filepath.Join(first.Dir, "shard-000.seg")
	intact, err := os.ReadFile(segment)
	if err != nil {
		t.Fatal(err)
	}

	overwrite := func(name string) error { return os.WriteFile(name, []byte("damaged"), 0o644) }
	for name, damage := range map[string]struct {
		file  string
		do    func(name string) error
		force bool
	}{
		"when forced":                       {"shard-000.seg", overwrite, true},
		"when the manifest is broken":       {"manifest.json", overwrite, false},
		"when a segment has the wrong size": {"shard-000.seg", overwrite, false},
		"when a segment is gone":            {"shard-000.seg", os.Remove, false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := damage.do(filepath.Join(first.Dir, damage.file)); err != nil {
				t.Fatal(err)
			}
			opts.Force = damage.force
			if again := mustBuild(t, corpus, opts); again.Reused {
				t.Error("the damaged generation was reused")
			}
			if got, err := os.ReadFile(segment); err != nil || !bytes.Equal(got, intact) {
				t.Errorf("the segment was not replaced (error %v)", err)
			}
			if _, err := readManifest(first.Dir); err != nil {
				t.Error(err)
			}
			checkEntries(t, opts.Out, "current", first.Manifest.Generation)
		})
	}
}

func TestBuildEmptyCorpus(t *testing.T) {
	repo := gittest.New(t)
	repo.CommitIndex()
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "empty", Dir: repo.Dir, Rev: "HEAD"})
	result := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 2, Indexer: useFakeIndexer(t, "ok")})

	if files, size := result.Manifest.Totals(); files != 0 || size != 0 {
		t.Errorf("Totals() = %d files, %d bytes, want none", files, size)
	}
	checkEntries(t, result.Dir, "manifest.json", "shard-000.seg", "shard-001.seg")
}

func TestBuildReportsIndexerFailure(t *testing.T) {
	small := sampleRepo(t)
	// More than a pipe holds, so that writing to a dead indexer fails.
	large := gittest.New(t)
	for i := range 20 {
		large.Write(fmt.Sprint(i), strings.Repeat("x", 1<<18))
	}
	large.CommitAll()

	for _, test := range []struct{ mode, want string }{
		{"fail at once", "no space left on device"},
		{"fail at end", "no space left on device"},
		{"exit 0 without reading", "before reading all"},
		{"exit 0 without writing", "no such file"},
	} {
		for name, repo := range map[string]*gittest.Repo{"small": small, "large": large} {
			if test.mode == "exit 0 without reading" && name == "small" {
				continue // everything fits in the pipe, so nobody can tell
			}
			t.Run(test.mode+"/"+name, func(t *testing.T) {
				old := gittest.New(t)
				old.CommitIndex()
				opts := BuildOptions{Out: t.TempDir(), Shards: 2, Indexer: useFakeIndexer(t, "ok")}
				before := mustBuild(t, mustOpenCorpus(t, testLimit, Source{Name: "old", Dir: old.Dir, Rev: "HEAD"}), opts)

				useFakeIndexer(t, test.mode)
				goroutines := runtime.NumGoroutine()
				_, err := Build(t.Context(), mustOpenCorpus(t, testLimit, Source{Name: "new", Dir: repo.Dir, Rev: "HEAD"}), opts)
				if err == nil {
					t.Fatal("no error")
				}
				if !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "shard-00") {
					t.Errorf("error %q does not name the shard and contain %q", err, test.want)
				}
				checkCurrent(t, opts.Out, before.Manifest.Generation)
				checkEntries(t, opts.Out, "current", before.Manifest.Generation)
				checkNoLeak(t, goroutines)
			})
		}
	}
}

// The indexers must not take the files read so far for the whole corpus.
func TestBuildReportsUnreadableRepository(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "readable")
	repo.CommitAll()
	random := make([]byte, 1<<16) // does not compress, so half the object is half the content
	rand.NewChaCha8([32]byte{}).Read(random)
	blob := repo.Stage(gittest.Regular, "b", hex.EncodeToString(random))
	repo.CommitIndex()

	object := filepath.Join(repo.Dir, ".git", "objects", blob[:2], blob[2:])
	data, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(object); err != nil { // git makes them read-only
		t.Fatal(err)
	}
	if err := os.WriteFile(object, data[:len(data)/2], 0o644); err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})
	_, err = Build(t.Context(), corpus, BuildOptions{Out: out, Shards: 2, Indexer: useFakeIndexer(t, "ok")})
	if err == nil || !strings.Contains(err.Error(), "git: exit status 128") || !strings.Contains(err.Error(), blob) {
		t.Errorf("got error %v, want git's complaint about object %s", err, blob)
	}
	checkEntries(t, out)
}

func TestBuildMissingIndexer(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	out := t.TempDir()
	_, err := Build(t.Context(), corpus, BuildOptions{Out: out, Shards: 2, Indexer: "/no/such/indexer"})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "/no/such/indexer") {
		t.Errorf("got error %v, want one saying the indexer does not exist", err)
	}
	checkEntries(t, out)
}

func TestBuildRejectsBadShardCounts(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	for _, shards := range []int{-1, 0, 1001} {
		_, err := Build(t.Context(), corpus, BuildOptions{Out: t.TempDir(), Shards: shards, Indexer: useFakeIndexer(t, "ok")})
		if err == nil || !strings.Contains(err.Error(), "between 1 and 1000") {
			t.Errorf("%d shards: got error %v, want one giving the allowed range", shards, err)
		}
	}
}

func TestBuildStopsWhenCancelled(t *testing.T) {
	repo := sampleRepo(t)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "sample", Dir: repo.Dir, Rev: "HEAD"})
	out := t.TempDir()
	indexer := useFakeIndexer(t, "hang")
	goroutines := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error)
	go func() {
		_, err := Build(ctx, corpus, BuildOptions{Out: out, Shards: 2, Indexer: indexer})
		done <- err
	}()
	waitForGlob(t, filepath.Join(out, ".building-*", "*", "*.started"), 2)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got error %v, want context.Canceled", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Build is still running after its context was cancelled")
	}
	checkEntries(t, out)
	checkNoLeak(t, goroutines)
}

// waitForGlob waits until count files match a pattern.
func waitForGlob(t *testing.T, pattern string, count int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("found %q for %s, want %d files", matches, pattern, count)
		}
	}
}

// checkNoLeak fails the test if goroutines started since before are still
// running. Those that are just finishing get a moment to do so.
func checkNoLeak(t *testing.T, before int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; {
		if time.Now().After(deadline) {
			stacks := make([]byte, 1<<20)
			t.Fatalf("goroutines leaked:\n%s", stacks[:runtime.Stack(stacks, true)])
		}
		time.Sleep(time.Millisecond)
	}
}
