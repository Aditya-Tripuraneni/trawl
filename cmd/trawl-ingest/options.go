package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Aditya-Tripuraneni/trawl/internal/ingest"
)

const usage = `Usage: trawl-ingest --repo NAME=PATH[@REV] [--repo ...] --out DIR [options]

Builds a search index from the files of one or more local git repositories.
Files are read from a commit, never from the working tree. Binary files, files
with a line of more than 256 KiB, symbolic links and submodules are left out.

The index goes to DIR/<generation>, where the name depends only on the input.
The link DIR/current then points at it, and DIR/previous at the one before.

  --repo NAME=PATH[@REV]  A repository to index. NAME is what search results
                          call it. PATH is its top directory, or a bare
                          repository. REV is a branch, tag or commit, and is
                          HEAD if left out. If PATH itself contains "@" and
                          the wrong part is taken for REV, write PATH/@REV.
  --out DIR               Where to put the index.
  --shards N              How many parts to split the index into (default 4).
  --max-file-bytes N      Leave out larger files (default 8388608, or 8 MiB).
  --indexer PATH          The trawl-index program. By default the one next to
                          trawl-ingest, or else the first one in PATH.
  --force                 Build the index even if it already exists.
  --delete-old            Afterwards delete all indexes in DIR but the current
                          and the previous one.
  --export DIR            Write the files that would be indexed to
                          DIR/NAME/<path>, to compare with other search tools.
                          DIR must be empty or not exist. A file whose name is
                          taken, as when a disk ignores case, gets a number
                          before its extension. Can be used with or without
                          --out.
`

type options struct {
	sources      []ingest.Source
	out          string
	shards       int
	maxFileBytes int64
	indexer      string
	force        bool
	deleteOld    bool
	export       string
}

// parseOptions returns flag.ErrHelp if the arguments ask for help.
func parseOptions(args []string) (*options, error) {
	var opts options
	flags := flag.NewFlagSet("trawl-ingest", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // the caller prints errors and help
	flags.Func("repo", "", func(value string) error {
		source, err := parseSource(value)
		opts.sources = append(opts.sources, source)
		return err
	})
	flags.StringVar(&opts.out, "out", "", "")
	flags.IntVar(&opts.shards, "shards", 4, "")
	flags.Int64Var(&opts.maxFileBytes, "max-file-bytes", 8<<20, "")
	flags.StringVar(&opts.indexer, "indexer", "", "")
	flags.BoolVar(&opts.force, "force", false, "")
	flags.BoolVar(&opts.deleteOld, "delete-old", false, "")
	flags.StringVar(&opts.export, "export", "", "")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case flags.NArg() > 0:
		return nil, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case len(opts.sources) == 0:
		return nil, errors.New("give at least one --repo")
	case opts.out == "" && opts.export == "":
		return nil, errors.New("give --out, --export or both")
	}
	return &opts, nil
}

// parseSource parses "name=path" or "name=path@revision". Paths and revisions
// may both contain "@", so it takes the longest path that is a directory.
func parseSource(value string) (ingest.Source, error) {
	name, location, _ := strings.Cut(value, "=")
	if location == "" {
		return ingest.Source{}, errors.New("want name=path or name=path@revision")
	}
	dir, rev := location, "HEAD"
	for !isDir(dir) {
		at := strings.LastIndexByte(dir, '@')
		if at < 0 {
			return ingest.Source{}, fmt.Errorf("no directory %s", dir)
		}
		dir, rev = location[:at], location[at+1:]
	}
	if rev == "" {
		return ingest.Source{}, errors.New(`no revision after "@"`)
	}
	return ingest.Source{Name: name, Dir: dir, Rev: rev}, nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// findIndexer looks for trawl-index next to the given program, which is where
// the build puts it, and then in PATH.
func findIndexer(executable string) (string, error) {
	// The program may have been started through a link in a bin directory.
	if target, err := filepath.EvalSymlinks(executable); err == nil {
		executable = target
	}
	sibling := filepath.Join(filepath.Dir(executable), "trawl-index")
	if indexer, err := exec.LookPath(sibling); err == nil {
		return indexer, nil
	}
	indexer, err := exec.LookPath("trawl-index")
	if err != nil {
		return "", fmt.Errorf("trawl-index is neither at %s nor in PATH; say where it is with --indexer", sibling)
	}
	return indexer, nil
}
