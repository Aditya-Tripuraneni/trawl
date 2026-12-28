package ingest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// ExportResult says what Export wrote.
type ExportResult struct {
	Files   int
	Bytes   int64
	Renamed int // files whose own name was taken
	Skipped Skipped
}

// Export writes the files of a corpus to dir/<repository>/<path>, so that other
// search tools can be compared on exactly the same input. dir must be empty or
// not exist, and appears only once it is complete.
//
// Some file systems take two names for the same: with xt_DSCP.c and xt_dscp.c
// in the Linux kernel, those that ignore case do. The second file then becomes
// xt_dscp~2.c, so that no content is lost and totals can still be compared.
func Export(ctx context.Context, corpus *Corpus, dir string) (*ExportResult, error) {
	result, err := export(ctx, corpus, dir)
	if err != nil {
		return nil, fmt.Errorf("export to %s: %w", dir, err)
	}
	return result, nil
}

func export(ctx context.Context, corpus *Corpus, dir string) (*ExportResult, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, errors.New("the directory is not empty")
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	temp, err := os.MkdirTemp(filepath.Dir(dir), ".exporting-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	staged := filepath.Join(temp, "corpus")
	if err := os.Mkdir(staged, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(staged)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	result := &ExportResult{}
	result.Skipped, err = corpus.each(ctx, func(doc *trawlv1.Document) error {
		renamed, err := exportFile(root, doc)
		if err != nil {
			return err
		}
		result.Files++
		result.Bytes += int64(len(doc.Content))
		if renamed {
			result.Renamed++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Go does not rename over a directory, not even an empty one.
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.Rename(staged, dir); err != nil {
		return nil, err
	}
	return result, nil
}

func exportFile(root *os.Root, doc *trawlv1.Document) (renamed bool, err error) {
	// Root keeps files inside the export, but "../x" could still land in the
	// directory of another repository.
	if !isPlainPath(string(doc.Path)) {
		return false, fmt.Errorf("refusing to write %q, which is not a plain relative path", doc.Path)
	}
	name := path.Join(doc.Repo, string(doc.Path))
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return false, err
	}
	file, err := createUnused(root, name)
	if err != nil {
		return false, err
	}
	if _, err := file.Write(doc.Content); err != nil {
		file.Close()
		return false, err
	}
	return path.Base(file.Name()) != path.Base(name), file.Close()
}

// createUnused creates a file called name or, if that exists, name with a
// number before its extension. It leaves it to the file system to say which
// names are the same.
func createUnused(root *os.Root, name string) (*os.File, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	candidate := name
	for n := 2; ; n++ {
		file, err := root.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if !errors.Is(err, fs.ErrExist) {
			return file, err
		}
		candidate = fmt.Sprintf("%s~%d%s", stem, n, ext)
	}
}

// isPlainPath reports whether a path from git names a file below the directory
// it is relative to, with no "." or ".." in it. Git refuses to create other
// paths, but a repository made with other tools can contain them.
func isPlainPath(p string) bool {
	return p != "." && filepath.IsLocal(p) && path.Clean(p) == p
}
