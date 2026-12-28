package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

func mustOpen(t *testing.T, dir, rev string) *Commit {
	t.Helper()
	commit, err := Open(t.Context(), dir, rev)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func mustList(t *testing.T, commit *Commit) *Listing {
	t.Helper()
	listing, err := commit.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

// contents reads every regular file of a commit.
func contents(t *testing.T, commit *Commit) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := commit.Read(t.Context(), mustList(t, commit).Files, func(f File, content []byte) error {
		if f.Size != int64(len(content)) {
			t.Errorf("%q: listed as %d bytes, read %d", f.Path, f.Size, len(content))
		}
		got[f.Path] = string(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func checkContents(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("got files %q, want %q", got, want)
	}
}

func TestReadsTheCommitNotTheWorkingTree(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", "committed\n")
	repo.Write("dir/b.txt", "also committed")
	first := repo.CommitAll()
	repo.Write("a.txt", "second version\n")
	repo.CommitAll()
	repo.Write("a.txt", "not committed")
	repo.Write("untracked.txt", "not committed")

	old := mustOpen(t, repo.Dir, first)
	if old.Hash() != first {
		t.Errorf("Hash() = %s, want %s", old.Hash(), first)
	}
	checkContents(t, contents(t, old), map[string]string{
		"a.txt": "committed\n", "dir/b.txt": "also committed",
	})
	checkContents(t, contents(t, mustOpen(t, repo.Dir, "HEAD")), map[string]string{
		"a.txt": "second version\n", "dir/b.txt": "also committed",
	})
}

func TestOpenResolvesRevisions(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "1")
	first := repo.CommitAll()
	repo.Git("tag", "--annotate", "--message=release", "v1")
	repo.Write("a", "2")
	second := repo.CommitAll()
	repo.Git("update-ref", "refs/tags/-dash", first)

	for rev, want := range map[string]string{
		"HEAD": second, "main": second, "HEAD~1": first, "v1": first, first[:12]: first, "-dash": first,
	} {
		if got := mustOpen(t, repo.Dir, rev).Hash(); got != want {
			t.Errorf("%s resolved to %s, want %s", rev, got, want)
		}
	}
}

func TestOpenRejectsBadRevisions(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "1")
	repo.CommitAll()
	repo.CommitAll()

	// "^HEAD" and "HEAD~1..HEAD" mean something to git, but not one commit.
	// "HEAD:a" is a file. "--all" must not be taken as an option.
	for _, rev := range []string{"", "no-such-branch", "^HEAD", "HEAD~1..HEAD", "HEAD:a", "--all", "--help"} {
		if commit, err := Open(t.Context(), repo.Dir, rev); err == nil {
			t.Errorf("revision %q resolved to %s, want an error", rev, commit.Hash())
		} else if !strings.Contains(err.Error(), fmt.Sprintf("%q", rev)) {
			t.Errorf("revision %q: error does not name it: %v", rev, err)
		}
	}
}

func TestOpenBareRepository(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", "hello")
	repo.CommitAll()
	bare := filepath.Join(t.TempDir(), "bare.git")
	repo.Git("clone", "--quiet", "--bare", repo.Dir, bare)

	checkContents(t, contents(t, mustOpen(t, bare, "HEAD")), map[string]string{"a.txt": "hello"})
}

func TestOpenThroughSymlink(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", "hello")
	repo.CommitAll()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo.Dir, link); err != nil {
		t.Fatal(err)
	}

	checkContents(t, contents(t, mustOpen(t, link, "HEAD")), map[string]string{"a.txt": "hello"})
}

// A clone that failed can leave an empty directory inside another repository.
// Git would then happily use the outer one.
func TestOpenDoesNotUseAnEnclosingRepository(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("data/a.txt", "hello")
	repo.CommitAll()

	_, err := Open(t.Context(), filepath.Join(repo.Dir, "data"), "HEAD")
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("got error %v, want one saying it is not a git repository", err)
	}
}

func TestOpenMissingDirectory(t *testing.T) {
	_, err := Open(t.Context(), filepath.Join(t.TempDir(), "missing"), "HEAD")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("got error %v, want one that wraps os.ErrNotExist", err)
	}
}

// Git hooks run with GIT_DIR set, which would override the directory we give.
func TestIgnoresGitEnvironment(t *testing.T) {
	wanted, other := gittest.New(t), gittest.New(t)
	wanted.Write("wanted", "1")
	wanted.CommitAll()
	other.Write("other", "2")
	other.CommitAll()
	t.Setenv("GIT_DIR", filepath.Join(other.Dir, ".git"))

	checkContents(t, contents(t, mustOpen(t, wanted.Dir, "HEAD")), map[string]string{"wanted": "1"})
}

func TestListSkipsSymlinksAndSubmodules(t *testing.T) {
	repo := gittest.New(t)
	repo.Stage(gittest.Regular, "file", "content")
	repo.Stage(gittest.Executable, "script", "#!/bin/sh\n")
	repo.Stage(gittest.Symlink, "link", "file")
	repo.StageObject(gittest.Submodule, strings.Repeat("ab", 20), "sub/one")
	repo.StageObject(gittest.Submodule, strings.Repeat("cd", 20), "sub/two")
	repo.CommitIndex()

	listing := mustList(t, mustOpen(t, repo.Dir, "HEAD"))
	var paths []string
	for _, f := range listing.Files {
		paths = append(paths, f.Path)
	}
	if want := []string{"file", "script"}; !slices.Equal(paths, want) {
		t.Errorf("listed %q, want %q", paths, want)
	}
	if listing.Symlinks != 1 || listing.Submodules != 2 {
		t.Errorf("counted %d symlinks and %d submodules, want 1 and 2", listing.Symlinks, listing.Submodules)
	}
}

func TestUnusualPathsAndContents(t *testing.T) {
	want := map[string]string{
		" leading and trailing ":  "spaces",
		"tab\tnewline\nquote\"\\": "control characters",
		"-dash":                   "looks like an option",
		"not-utf8-\xff\xfe":       "bytes",
		"dir with space/ünïcode":  "text",
		"empty":                   "",
		"newlines":                "\n\n\n",
		"binary":                  "a\x00b\x00",
		"looks/like/a/header":     strings.Repeat("ab", 20) + " blob 3\nabc\n",
		"same content":            "text",
	}
	repo := gittest.New(t)
	for path, content := range want {
		repo.Stage(gittest.Regular, path, content)
	}
	repo.CommitIndex()

	checkContents(t, contents(t, mustOpen(t, repo.Dir, "HEAD")), want)
}

func TestEmptyTree(t *testing.T) {
	repo := gittest.New(t)
	repo.CommitIndex()

	checkContents(t, contents(t, mustOpen(t, repo.Dir, "HEAD")), map[string]string{})
}

func TestReadKeepsTheGivenOrder(t *testing.T) {
	repo := gittest.New(t)
	for i := range 50 {
		repo.Write(fmt.Sprintf("f%02d", i), fmt.Sprint(i))
	}
	repo.CommitAll()
	commit := mustOpen(t, repo.Dir, "HEAD")
	files := mustList(t, commit).Files
	slices.Reverse(files)

	var got []File
	err := commit.Read(t.Context(), files, func(f File, _ []byte) error {
		got = append(got, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, files) {
		t.Errorf("read %v, want %v", got, files)
	}
}

// objectFile returns where git keeps a loose object.
func objectFile(repo *gittest.Repo, id string) string {
	return filepath.Join(repo.Dir, ".git", "objects", id[:2], id[2:])
}

func TestListReportsMissingObject(t *testing.T) {
	repo := gittest.New(t)
	blob := repo.Stage(gittest.Regular, "gone", "content")
	repo.CommitIndex()
	if err := os.Remove(objectFile(repo, blob)); err != nil {
		t.Fatal(err)
	}

	_, err := mustOpen(t, repo.Dir, "HEAD").List(t.Context())
	if err == nil || !strings.Contains(err.Error(), `"gone"`) {
		t.Errorf("got error %v, want one naming the file", err)
	}
}

// In a partial clone git fetches what is missing, one object at a time.
func TestDoesNotUseTheNetwork(t *testing.T) {
	origin := gittest.New(t)
	origin.Write("file", "content")
	origin.CommitAll()
	origin.Git("config", "uploadpack.allowFilter", "true")
	clone := gittest.New(t)
	clone.Git("fetch", "--quiet", "--filter=blob:none", "file://"+origin.Dir, "main")
	clone.Git("config", "remote.origin.url", "file://"+origin.Dir)
	clone.Git("config", "remote.origin.promisor", "true")

	files, err := mustOpen(t, clone.Dir, "FETCH_HEAD").List(t.Context())
	if err == nil {
		t.Errorf("found the files %v, want an error saying that one is missing", files)
	}
}

func TestReadReportsDamagedObject(t *testing.T) {
	repo := gittest.New(t)
	blob := repo.Stage(gittest.Regular, "damaged", "content")
	repo.CommitIndex()
	commit := mustOpen(t, repo.Dir, "HEAD")
	files := mustList(t, commit).Files

	object := objectFile(repo, blob)
	if err := os.Remove(object); err != nil { // git makes them read-only
		t.Fatal(err)
	}
	if err := os.WriteFile(object, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := commit.Read(t.Context(), files, func(File, []byte) error { return nil })
	if err == nil {
		t.Fatal("no error for a damaged object")
	}
	// Git's own explanation goes to its stderr.
	for _, want := range []string{`"damaged"`, "unable to unpack"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// useFakeGit puts a shell script named git first in PATH.
func useFakeGit(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestReadWhenGitExitsEarly(t *testing.T) {
	repo := gittest.New(t)
	blob := repo.Stage(gittest.Regular, "a", "0123456789")
	repo.Stage(gittest.Regular, "b", "second")
	repo.CommitIndex()
	commit := mustOpen(t, repo.Dir, "HEAD")
	files := mustList(t, commit).Files

	for name, output := range map[string]string{
		"before any output":  ``,
		"inside a header":    `printf '` + blob + ` bl'`,
		"inside a file":      `printf '` + blob + ` blob 10\n01234'`,
		"between two files":  `printf '` + blob + ` blob 10\n0123456789\n'`,
		"before the newline": `printf '` + blob + ` blob 10\n0123456789'`,
	} {
		t.Run(name, func(t *testing.T) {
			useFakeGit(t, output+"\necho 'fatal: out of luck' >&2\nexit 128\n")
			err := commit.Read(t.Context(), files, func(File, []byte) error { return nil })
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range []string{"exit status 128", "fatal: out of luck"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}

	t.Run("with status 0", func(t *testing.T) {
		useFakeGit(t, "exit 0\n")
		if err := commit.Read(t.Context(), files, func(File, []byte) error { return nil }); err == nil {
			t.Error("no error although nothing was read")
		}
	})
}

// bigRepo holds far more than fits in a pipe, so that git is always in the
// middle of writing when a reader stops.
func bigRepo(t *testing.T) (*Commit, []File) {
	t.Helper()
	repo := gittest.New(t)
	for i := range 20 {
		repo.Write(fmt.Sprint(i), strings.Repeat(fmt.Sprintf("line %d\n", i), 1<<15))
	}
	repo.CommitAll()
	commit := mustOpen(t, repo.Dir, "HEAD")
	return commit, mustList(t, commit).Files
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

func TestReadStopsWhenTheCallbackFails(t *testing.T) {
	commit, files := bigRepo(t)
	before := runtime.NumGoroutine()

	failure := errors.New("disk full")
	calls := 0
	err := commit.Read(t.Context(), files, func(File, []byte) error {
		calls++
		return failure
	})
	if err != failure {
		t.Errorf("got error %v, want the callback's own", err)
	}
	if calls != 1 {
		t.Errorf("callback ran %d times after failing, want 1", calls)
	}
	checkNoLeak(t, before)
}

func TestReadStopsWhenCancelled(t *testing.T) {
	commit, files := bigRepo(t)
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := commit.Read(ctx, files, func(File, []byte) error {
		calls++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got error %v, want context.Canceled", err)
	}
	if calls == len(files) {
		t.Error("every file was read despite the cancellation")
	}
	checkNoLeak(t, before)
}

func TestCancelledBeforeStart(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a", "1")
	repo.CommitAll()
	commit := mustOpen(t, repo.Dir, "HEAD")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := Open(ctx, repo.Dir, "HEAD"); !errors.Is(err, context.Canceled) {
		t.Errorf("Open: got error %v, want context.Canceled", err)
	}
	if _, err := commit.List(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("List: got error %v, want context.Canceled", err)
	}
}
