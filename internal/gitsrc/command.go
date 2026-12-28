package gitsrc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// redirects are the environment variables that make git use another repository
// than the one at the directory it is given. Git sets some of them for hooks.
var redirects = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_COMMON_DIR",
	"GIT_DIR",
	"GIT_OBJECT_DIRECTORY",
	"GIT_WORK_TREE",
}

// newGit prepares a git command for the repository at dir, which must be an
// absolute path without symbolic links. The buffer collects its stderr.
func newGit(ctx context.Context, dir string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	// Replacement refs would give contents that do not belong to the commit.
	args = append([]string{"--no-replace-objects", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(redirects, name)
	})
	// Without this, git given a directory that is not a repository goes on to
	// look in the directories above it.
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	// In a partial clone git would fetch every missing file on its own, over the
	// network. Old versions of git ignore this variable.
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	// A process that git left behind could hold stderr open forever.
	cmd.WaitDelay = 5 * time.Second
	return cmd, stderr
}

// output runs a git command and returns what it prints.
func output(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd, stderr := newGit(ctx, dir, args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, gitError(ctx, err, stderr)
	}
	return out, nil
}

// gitError explains why a git command failed: because it was cancelled, or for
// the reason git gave.
func gitError(ctx context.Context, err error, stderr *bytes.Buffer) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if message := bytes.TrimSpace(stderr.Bytes()); len(message) > 0 {
		return fmt.Errorf("git: %w: %s", err, message)
	}
	return fmt.Errorf("git: %w", err)
}
