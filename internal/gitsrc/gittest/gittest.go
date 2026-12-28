// Package gittest creates throwaway git repositories for tests.
package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Modes that git records for tree entries.
const (
	Regular    = "100644"
	Executable = "100755"
	Symlink    = "120000"
	Submodule  = "160000"
)

// Repo is a temporary repository, deleted when its test ends.
type Repo struct {
	Dir string
	t   testing.TB
}

// New creates an empty repository with a working tree.
func New(t testing.TB) *Repo {
	t.Helper()
	r := &Repo{Dir: t.TempDir(), t: t}
	r.Git("init", "--quiet", "--initial-branch=main")
	return r
}

// Git runs a git command in the repository and returns its trimmed output.
func (r *Repo) Git(args ...string) string {
	r.t.Helper()
	return r.GitInput("", args...)
}

// GitInput is Git with something on standard input.
func (r *Repo) GitInput(stdin string, args ...string) string {
	r.t.Helper()
	settings := []string{
		"-C", r.Dir,
		"-c", "user.name=Test",
		"-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false",
		// Lets tests commit names that differ only in case on any system.
		"-c", "core.ignorecase=false",
	}
	cmd := exec.Command("git", append(settings, args...)...)
	// The developer's own configuration must not change what tests see, and
	// fixed dates keep commit ids the same from run to run.
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
	)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// Write puts a file in the working tree without committing it.
func (r *Repo) Write(path, content string) {
	r.t.Helper()
	file := filepath.Join(r.Dir, path)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// Stage adds an entry straight to the index, for names and modes that the file
// system or git's own checks on the working tree would not allow. It returns
// the id of the blob.
func (r *Repo) Stage(mode, path, content string) string {
	r.t.Helper()
	blob := r.GitInput(content, "hash-object", "-w", "--stdin")
	r.StageObject(mode, blob, path)
	return blob
}

// StageObject is Stage for an object id that need not exist, such as the
// commit of a submodule.
func (r *Repo) StageObject(mode, object, path string) {
	r.t.Helper()
	r.GitInput(mode+" "+object+"\t"+path+"\x00", "update-index", "-z", "--index-info")
}

// CommitAll commits the working tree and returns the commit id.
func (r *Repo) CommitAll() string {
	r.t.Helper()
	r.Git("add", "--all")
	return r.CommitIndex()
}

// CommitIndex commits what has been staged and returns the commit id.
func (r *Repo) CommitIndex() string {
	r.t.Helper()
	r.Git("commit", "--quiet", "--allow-empty", "--message=test")
	return r.Git("rev-parse", "HEAD")
}

// CommitTree commits an existing tree object, and returns the commit id. With
// `git mktree` this gives commits that no well-behaved git would create.
func (r *Repo) CommitTree(tree string) string {
	r.t.Helper()
	return r.Git("commit-tree", "-m", "test", tree)
}
