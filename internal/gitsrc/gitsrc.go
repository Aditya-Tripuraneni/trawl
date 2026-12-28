// Package gitsrc reads the files of one commit from a local git repository.
//
// It asks git itself, so every repository layout and object format that the
// installed git understands works here too. The working tree is never read.
package gitsrc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// Commit is one commit of a local repository. It is safe for concurrent use.
type Commit struct {
	dir  string
	hash string
}

// File is a regular file in a commit.
type File struct {
	Path string // as git stores it: any bytes but NUL, separated by slashes
	Size int64
	blob string
}

// Listing is what a commit contains.
type Listing struct {
	Files      []File // in byte order of their paths
	Symlinks   int
	Submodules int
}

// Open finds the commit that rev names in the repository at dir, which may be
// bare. dir must be the top of the repository rather than a directory inside
// it.
func Open(ctx context.Context, dir, rev string) (*Commit, error) {
	// Git compares GIT_CEILING_DIRECTORIES, set in newGit, with real paths.
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("find repository: %w", err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("find repository: %w", err)
	}

	out, err := output(ctx, dir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve revision %q in %s: %w", rev, dir, err)
	}
	hash := strings.TrimSpace(string(out))
	// Git accepts "^main", which excludes a commit instead of naming one, and
	// prints it with the "^" still in front.
	if _, err := hex.DecodeString(hash); err != nil {
		return nil, fmt.Errorf("resolve revision %q in %s: not a single commit", rev, dir)
	}
	return &Commit{dir: dir, hash: hash}, nil
}

// Hash returns the full commit id.
func (c *Commit) Hash() string { return c.hash }

// List returns the regular files of the commit, and counts what it leaves out.
func (c *Commit) List(ctx context.Context) (*Listing, error) {
	out, err := output(ctx, c.dir, "ls-tree", "-r", "-z", "-l", c.hash)
	if err != nil {
		return nil, fmt.Errorf("list files of %s in %s: %w", c.hash, c.dir, err)
	}
	listing := &Listing{}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue // after the last NUL
		}
		if err := listing.add(string(entry)); err != nil {
			return nil, fmt.Errorf("list files of %s in %s: %w", c.hash, c.dir, err)
		}
	}
	return listing, nil
}

// add parses "<mode> <type> <object> <padded size>\t<path>".
func (l *Listing) add(entry string) error {
	meta, path, _ := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if len(fields) != 4 {
		return fmt.Errorf("unexpected line from git ls-tree: %q", entry)
	}
	mode, blob, size := fields[0], fields[2], fields[3]
	switch mode {
	case "120000":
		l.Symlinks++
		return nil
	case "160000":
		l.Submodules++
		return nil
	}
	// For an object that it cannot find, git prints "BAD" and carries on.
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return fmt.Errorf("%q: object %s is missing or damaged", path, blob)
	}
	l.Files = append(l.Files, File{Path: path, Size: n, blob: blob})
	return nil
}

// Read calls fn with the content of each file, in the order given. fn may keep
// the slice. If fn returns an error, Read stops and returns that error as is.
func (c *Commit) Read(ctx context.Context, files []File, fn func(f File, content []byte) error) error {
	var ids bytes.Buffer
	for _, f := range files {
		ids.WriteString(f.blob)
		ids.WriteByte('\n')
	}
	cmd, stderr := newGit(ctx, c.dir, "cat-file", "--batch", "--buffer")
	cmd.Stdin = &ids
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("read files from %s: %w", c.dir, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("read files from %s: %w", c.dir, gitError(ctx, err, stderr))
	}

	var fnErr error
	err = readBatch(stdout, files, func(f File, content []byte) error {
		fnErr = fn(f, content)
		return fnErr
	})
	// If reading stopped early, git may be blocked on a full pipe, and Wait
	// would never return. With the pipe closed, git's next write ends it.
	stdout.Close()
	waitErr := cmd.Wait()

	if fnErr != nil {
		return fnErr
	}
	// When git dies, its exit status says more than the output being short.
	if waitErr != nil && (err == nil || errors.Is(err, io.ErrUnexpectedEOF)) {
		err = waitErr
	}
	if err != nil {
		return fmt.Errorf("read files from %s: %w", c.dir, gitError(ctx, err, stderr))
	}
	return nil
}

// readBatch parses the output of git cat-file --batch, which is
// "<object> <type> <size>\n<content>\n" for each file.
func readBatch(r io.Reader, files []File, fn func(File, []byte) error) error {
	in := bufio.NewReaderSize(r, 1<<16)
	for _, f := range files {
		header, err := in.ReadString('\n')
		if err != nil {
			return fmt.Errorf("%q: %w", f.Path, unexpectedEOF(err))
		}
		if want := fmt.Sprintf("%s blob %d\n", f.blob, f.Size); header != want {
			return fmt.Errorf("%q: unexpected answer %q", f.Path, strings.TrimSpace(header))
		}
		content := make([]byte, f.Size)
		if _, err := io.ReadFull(in, content); err != nil {
			return fmt.Errorf("%q: %w", f.Path, unexpectedEOF(err))
		}
		if _, err := in.Discard(1); err != nil {
			return fmt.Errorf("%q: %w", f.Path, unexpectedEOF(err))
		}
		if err := fn(f, content); err != nil {
			return err
		}
	}
	return nil
}

// unexpectedEOF is for places where the input must not end.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
