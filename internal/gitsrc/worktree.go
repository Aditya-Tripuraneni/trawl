package gitsrc

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Top returns the top directory of the working tree that dir is in.
func Top(ctx context.Context, dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	cmd, stderr := newGit(ctx, dir, "rev-parse", "--show-toplevel")
	// Unlike everywhere else, looking in the directories above is the point.
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES=")
	out, err := cmd.Output()
	if err != nil {
		return "", gitError(ctx, err, stderr)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// Changes are the files, sorted, that differ between a working tree and its last
// commit.
type Changes struct {
	Changed []string // that are in the commit, but have other content now or are gone
	New     []string // that are not in the commit
}

// FindChanges returns the changes in the working tree at top. A renamed file is one
// that is gone, and one that is new. New files that git is not told about yet are
// included only if untracked is set, but never those that it is told to ignore.
// Looking for them can take ten times as long.
func FindChanges(ctx context.Context, top string, untracked bool) (*Changes, error) {
	top, err := filepath.EvalSymlinks(top) // see newGit
	if err != nil {
		return nil, fmt.Errorf("find repository: %w", err)
	}
	mode := "no"
	if untracked {
		mode = "all"
	}
	// Without locks, so that it never gets in the way of a git command that the
	// user runs. With --no-renames, a renamed file is one deleted and one added.
	out, err := output(ctx, top, "--no-optional-locks", "status", "--porcelain", "-z",
		"--no-renames", "--ignore-submodules=all", "--untracked-files="+mode)
	if err != nil {
		return nil, fmt.Errorf("find changed files in %s: %w", top, err)
	}
	changes := &Changes{}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue // after the last NUL
		}
		if len(entry) < 4 { // "XY path"
			return nil, fmt.Errorf("find changed files in %s: unexpected entry %q", top, entry)
		}
		path := string(entry[3:])
		if entry[0] == '?' || entry[0] == 'A' {
			changes.New = append(changes.New, path)
		} else {
			changes.Changed = append(changes.Changed, path)
		}
	}
	slices.Sort(changes.Changed)
	slices.Sort(changes.New)
	return changes, nil
}

// HasCommits reports whether any branch or tag of the repository at top has a
// commit.
func HasCommits(ctx context.Context, top string) (bool, error) {
	top, err := filepath.EvalSymlinks(top) // see newGit
	if err != nil {
		return false, fmt.Errorf("find repository: %w", err)
	}
	out, err := output(ctx, top, "rev-list", "--all", "--max-count=1")
	return len(out) > 0, err
}
