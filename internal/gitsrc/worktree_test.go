package gitsrc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

// realDir is what git calls the directory: on macOS, temporary directories are
// reached through a symbolic link.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTopIsFoundFromInside(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a/b/c.txt", "text\n")
	want := realDir(t, repo.Dir)
	for _, dir := range []string{"", "a", "a/b"} {
		got, err := Top(t.Context(), filepath.Join(repo.Dir, dir))
		if err != nil || got != want {
			t.Errorf("from %q: got %q, %v, want %q", dir, got, err, want)
		}
	}
}

// Git sets GIT_DIR for hooks. The project is still the one of the directory.
func TestTopIgnoresTheEnvironment(t *testing.T) {
	repo, other := gittest.New(t), gittest.New(t)
	t.Setenv("GIT_DIR", filepath.Join(other.Dir, ".git"))
	t.Setenv("GIT_WORK_TREE", other.Dir)
	if got, err := Top(t.Context(), repo.Dir); err != nil || got != realDir(t, repo.Dir) {
		t.Errorf("got %q, %v, want %q", got, err, repo.Dir)
	}
}

func TestTopOutsideOfARepository(t *testing.T) {
	bare := t.TempDir()
	gittest.New(t).Git("init", "--quiet", "--bare", bare)
	for name, dir := range map[string]string{"plain directory": t.TempDir(), "bare repository": bare} {
		if got, err := Top(t.Context(), dir); err == nil {
			t.Errorf("%s: got %q, want an error", name, got)
		}
	}
}

func TestChanged(t *testing.T) {
	repo := gittest.New(t)
	for _, name := range []string{"same.txt", "edited.txt", "staged.txt", "deleted.txt", "old name.txt", "dir/with space\n.txt"} {
		repo.Write(name, strings.Repeat("content of "+name+"\n", 10))
	}
	repo.Write(".gitignore", "*.log\n")
	repo.CommitAll()
	if got, err := FindChanges(t.Context(), repo.Dir, true); err != nil || len(got.Changed)+len(got.New) != 0 {
		t.Errorf("right after a commit: got %q, %v, want none", got, err)
	}

	repo.Write("edited.txt", "edited\n")
	repo.Write("staged.txt", "staged\n")
	repo.Write("dir/with space\n.txt", "edited\n")
	repo.Git("add", "staged.txt")
	repo.Git("mv", "old name.txt", "new name.txt")
	if err := os.Remove(filepath.Join(repo.Dir, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	repo.Write("untracked/a.txt", "new\n")
	repo.Write("untracked/b.txt", "new\n")
	repo.Write("ignored.log", "new\n")

	// A renamed file is one that is gone, and one that is new.
	changed := []string{"deleted.txt", "dir/with space\n.txt", "edited.txt", "old name.txt", "staged.txt"}
	for _, tc := range []struct {
		untracked bool
		added     []string
	}{
		{false, []string{"new name.txt"}},
		{true, []string{"new name.txt", "untracked/a.txt", "untracked/b.txt"}},
	} {
		got, err := FindChanges(t.Context(), repo.Dir, tc.untracked)
		if err != nil || !slices.Equal(got.Changed, changed) || !slices.Equal(got.New, tc.added) {
			t.Errorf("untracked %v: got %q, %v, want %q and %q", tc.untracked, got, err, changed, tc.added)
		}
	}
}

// The user's own settings must not hide anything.
func TestChangedIgnoresSettings(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", strings.Repeat("some text\n", 10))
	repo.CommitAll()
	repo.Git("config", "status.showUntrackedFiles", "no")
	repo.Git("config", "status.relativePaths", "true")
	repo.Git("config", "status.renames", "copies")
	repo.Git("mv", "a.txt", "b.txt")
	repo.Write("new.txt", "new\n")
	got, err := FindChanges(t.Context(), repo.Dir, true)
	if err != nil || !slices.Equal(got.Changed, []string{"a.txt"}) || !slices.Equal(got.New, []string{"b.txt", "new.txt"}) {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestHasCommits(t *testing.T) {
	repo := gittest.New(t)
	for _, want := range []bool{false, true} {
		if got, err := HasCommits(t.Context(), repo.Dir); err != nil || got != want {
			t.Errorf("got %v, %v, want %v", got, err, want)
		}
		repo.CommitAll()
	}
	if _, err := HasCommits(t.Context(), t.TempDir()); err == nil {
		t.Error("no error for a directory that is not a repository")
	}
}
