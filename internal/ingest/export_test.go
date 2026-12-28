package ingest

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

// readTree returns every file below dir by its relative path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		files[name] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestExportWritesTheIndexedFiles(t *testing.T) {
	one, two := sampleRepo(t), gittest.New(t)
	two.Stage(gittest.Executable, "dir with space/new\nline", "text")
	two.Stage(gittest.Regular, "large", strings.Repeat("x", testLimit+1))
	two.Stage(gittest.Symlink, "link", "/etc/passwd")
	two.CommitIndex()
	corpus := mustOpenCorpus(t, testLimit,
		Source{Name: "one", Dir: one.Dir, Rev: "HEAD"}, Source{Name: "group/two", Dir: two.Dir, Rev: "HEAD"})

	result := mustBuild(t, corpus, BuildOptions{Out: t.TempDir(), Shards: 3, Indexer: useFakeIndexer(t, "ok")})
	want := map[string]string{}
	for _, shard := range result.Manifest.Shards {
		for _, doc := range readFakeSegment(t, filepath.Join(result.Dir, shard.File)) {
			want[string(doc.Repo)+"/"+string(doc.Path)] = string(doc.Content)
		}
	}

	parent := t.TempDir()
	dir := filepath.Join(parent, "corpus")
	exported, err := Export(t.Context(), corpus, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dir); !maps.Equal(got, want) {
		t.Errorf("exported %q, want %q", got, want)
	}
	files, size := result.Manifest.Totals()
	if wantResult := (ExportResult{Files: files, Bytes: size, Skipped: result.Manifest.Skipped}); *exported != wantResult {
		t.Errorf("result is %+v, want %+v", *exported, wantResult)
	}
	checkEntries(t, parent, "corpus")
}

func TestExportNeedsAnEmptyDirectory(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "1")
	repo.CommitAll()
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})

	t.Run("empty", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Export(t.Context(), corpus, dir); err != nil {
			t.Fatal(err)
		}
		if got, want := readTree(t, dir), map[string]string{"r/a": "1"}; !maps.Equal(got, want) {
			t.Errorf("exported %q, want %q", got, want)
		}
	})
	t.Run("not empty", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Export(t.Context(), corpus, dir); err == nil || !strings.Contains(err.Error(), "not empty") {
			t.Errorf("got error %v, want one saying the directory is not empty", err)
		}
		if got, want := readTree(t, dir), map[string]string{"mine": "keep"}; !maps.Equal(got, want) {
			t.Errorf("directory now holds %q, want %q", got, want)
		}
	})
	t.Run("a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Export(t.Context(), corpus, file); err == nil {
			t.Error("no error for a file in place of the directory")
		}
		if got, err := os.ReadFile(file); err != nil || string(got) != "keep" {
			t.Errorf("the file was changed to %q (error %v)", got, err)
		}
	})
}

func TestExportRefusesPathsThatEscape(t *testing.T) {
	repo := gittest.New(t)
	blob := repo.GitInput("evil", "hash-object", "-w", "--stdin")
	inner := repo.GitInput("100644 blob "+blob+"\tevil\n", "mktree")
	outer := repo.GitInput("040000 tree "+inner+"\t..\n", "mktree")
	commit := repo.CommitTree(outer)
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "r", Dir: repo.Dir, Rev: commit})

	parent := t.TempDir()
	_, err := Export(t.Context(), corpus, filepath.Join(parent, "corpus"))
	if err == nil || !strings.Contains(err.Error(), `"../evil"`) {
		t.Errorf("got error %v, want one naming the path", err)
	}
	checkEntries(t, parent)
}

func TestIsPlainPath(t *testing.T) {
	for path, want := range map[string]bool{
		"a": true, "a/b": true, "..a/b..": true, ".hidden": true, "\xff": true,
		"": false, ".": false, "..": false, "../a": false, "a/../b": false, "a/..": false,
		"/a": false, "a//b": false, "./a": false, "a/": false,
	} {
		if got := isPlainPath(path); got != want {
			t.Errorf("isPlainPath(%q) = %v, want %v", path, got, want)
		}
	}
}

// Two files can end up under one name: here because one repository's name
// extends the other's, and in the Linux kernel on file systems that ignore
// case. Losing one would make benchmark results disagree.
func TestExportKeepsFilesWhoseNamesCollide(t *testing.T) {
	one, two := gittest.New(t), gittest.New(t)
	one.Write("b/x.c", "first")
	one.Write("b/x~2.c", "has the name that x.c would get")
	one.Write("b/Makefile", "third")
	one.CommitAll()
	two.Write("x.c", "fourth")
	two.Write("Makefile", "fifth")
	two.CommitAll()
	corpus := mustOpenCorpus(t, testLimit,
		Source{Name: "a", Dir: one.Dir, Rev: "HEAD"}, Source{Name: "a/b", Dir: two.Dir, Rev: "HEAD"})

	dir := filepath.Join(t.TempDir(), "corpus")
	result, err := Export(t.Context(), corpus, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"a/b/x.c": "first", "a/b/x~2.c": "has the name that x.c would get", "a/b/x~3.c": "fourth",
		"a/b/Makefile": "third", "a/b/Makefile~2": "fifth",
	}
	if got := readTree(t, dir); !maps.Equal(got, want) {
		t.Errorf("exported %q, want %q", got, want)
	}
	if result.Files != 5 || result.Renamed != 2 {
		t.Errorf("result is %+v, want 5 files, 2 of them renamed", result)
	}
}

func TestExportKeepsFilesThatDifferInCase(t *testing.T) {
	repo := gittest.New(t)
	repo.Stage(gittest.Regular, "net/xt_DSCP.c", "match")
	repo.Stage(gittest.Regular, "net/xt_dscp.c", "target")
	repo.Stage(gittest.Regular, "Net/other.c", "in a directory that differs in case")
	repo.CommitIndex()
	corpus := mustOpenCorpus(t, testLimit, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"})

	dir := filepath.Join(t.TempDir(), "corpus")
	result, err := Export(t.Context(), corpus, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Which names they get depends on the file system. The contents must not.
	got := slices.Sorted(maps.Values(readTree(t, dir)))
	if want := []string{"in a directory that differs in case", "match", "target"}; !slices.Equal(got, want) {
		t.Errorf("exported contents %q, want %q", got, want)
	}
	if result.Files != 3 {
		t.Errorf("result says %d files, want 3", result.Files)
	}
}

// A file and a directory of the same name cannot both be written.
func TestExportRefusesAFileInPlaceOfADirectory(t *testing.T) {
	one, two := gittest.New(t), gittest.New(t)
	one.Write("b", "file")
	one.CommitAll()
	two.Write("x", "inside a directory")
	two.CommitAll()
	corpus := mustOpenCorpus(t, testLimit,
		Source{Name: "a", Dir: one.Dir, Rev: "HEAD"}, Source{Name: "a/b", Dir: two.Dir, Rev: "HEAD"})

	parent := t.TempDir()
	if _, err := Export(t.Context(), corpus, filepath.Join(parent, "corpus")); err == nil || !strings.Contains(err.Error(), "a/b") {
		t.Errorf("got error %v, want one naming the directory", err)
	}
	checkEntries(t, parent)
}
