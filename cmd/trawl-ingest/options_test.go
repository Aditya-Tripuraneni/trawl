package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/ingest"
)

// mkdirs creates directories below a temporary one, which it returns.
func mkdirs(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestParseSource(t *testing.T) {
	root := mkdirs(t, "plain", "with@at", "with=equals", "both", "both@v1", "dir@x/repo")

	for _, test := range []struct{ arg, name, dir, rev string }{
		{"r=ROOT/plain", "r", "ROOT/plain", "HEAD"},
		{"r=ROOT/plain@v1", "r", "ROOT/plain", "v1"},
		{"group/r=ROOT/plain@origin/main", "group/r", "ROOT/plain", "origin/main"},
		{"r=ROOT/plain@HEAD@{1}", "r", "ROOT/plain", "HEAD@{1}"},
		{"r=ROOT/plain@v1=rc", "r", "ROOT/plain", "v1=rc"},
		{"r=ROOT/with@at", "r", "ROOT/with@at", "HEAD"},
		{"r=ROOT/with@at@v1", "r", "ROOT/with@at", "v1"},
		{"r=ROOT/with=equals@v1", "r", "ROOT/with=equals", "v1"},
		{"r=ROOT/dir@x/repo", "r", "ROOT/dir@x/repo", "HEAD"},
		{"r=ROOT/dir@x/repo@v1", "r", "ROOT/dir@x/repo", "v1"},
		// Both readings are possible: a directory that exists wins, and a
		// slash before the "@" asks for the other one.
		{"r=ROOT/both@v1", "r", "ROOT/both@v1", "HEAD"},
		{"r=ROOT/both/@v1", "r", "ROOT/both/", "v1"},
	} {
		got, err := parseSource(strings.Replace(test.arg, "ROOT", root, 1))
		want := ingest.Source{Name: test.name, Dir: strings.Replace(test.dir, "ROOT", root, 1), Rev: test.rev}
		if err != nil || got != want {
			t.Errorf("%s: got %+v, error %v, want %+v", test.arg, got, err, want)
		}
	}
}

func TestParseSourceErrors(t *testing.T) {
	root := mkdirs(t, "plain")
	for arg, want := range map[string]string{
		"":                           "name=path",
		"linux":                      "name=path",
		"linux=":                     "name=path",
		"linux=" + root + "/typo":    "no directory " + root + "/typo",
		"linux=" + root + "/typo@v1": "no directory " + root + "/typo",
		"linux=" + root + "/plain@":  "no revision after",
	} {
		if got, err := parseSource(arg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %+v, error %v, want an error containing %q", arg, got, err, want)
		}
	}
}

func TestParseOptions(t *testing.T) {
	root := mkdirs(t, "a", "b")
	a, b := "a="+root+"/a", "b="+root+"/b@v1"

	got, err := parseOptions([]string{"--repo", a, "--repo=" + b, "--out", "idx"})
	if err != nil {
		t.Fatal(err)
	}
	sources := []ingest.Source{{Name: "a", Dir: root + "/a", Rev: "HEAD"}, {Name: "b", Dir: root + "/b", Rev: "v1"}}
	if !slices.Equal(got.sources, sources) {
		t.Errorf("sources are %+v, want %+v", got.sources, sources)
	}
	if got.shards != 4 || got.maxFileBytes != 8<<20 || got.force || got.deleteOld || got.indexer != "" || got.export != "" {
		t.Errorf("unexpected defaults: %+v", got)
	}

	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"no repository":   {[]string{"--out", "idx"}, "--repo"},
		"no destination":  {[]string{"--repo", a}, "--out"},
		"bad repository":  {[]string{"--repo", "a", "--out", "idx"}, "name=path"},
		"extra argument":  {[]string{"--repo", a, "--out", "idx", "extra"}, `"extra"`},
		"unknown option":  {[]string{"--colour"}, "colour"},
		"shards no digit": {[]string{"--shards", "many"}, "many"},
	} {
		if _, err := parseOptions(test.args); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got error %v, want one containing %q", name, err, test.want)
		}
	}
	if _, err := parseOptions([]string{"--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("--help: got error %v, want flag.ErrHelp", err)
	}
}

func TestFindIndexer(t *testing.T) {
	program := func(dir string) string {
		file := filepath.Join(dir, "trawl-index")
		if err := os.WriteFile(file, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		return file
	}
	// Temporary directories can be behind a symbolic link, as on macOS.
	siblingDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pathDir, linkDir := t.TempDir(), t.TempDir()
	self := filepath.Join(siblingDir, "trawl-ingest")
	if err := os.WriteFile(self, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "trawl-ingest")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", pathDir)
	if got, err := findIndexer(self); err == nil || !strings.Contains(err.Error(), "--indexer") {
		t.Errorf("got %q, error %v, want an error that mentions --indexer", got, err)
	}
	inPath := program(pathDir)
	if got, err := findIndexer(self); err != nil || got != inPath {
		t.Errorf("got %q, error %v, want %q from PATH", got, err, inPath)
	}
	sibling := program(siblingDir)
	for _, executable := range []string{self, link} {
		if got, err := findIndexer(executable); err != nil || got != sibling {
			t.Errorf("got %q, error %v, want %q next to the program", got, err, sibling)
		}
	}
}
