package ingest

import (
	"maps"
	"slices"
	"strings"
	"testing"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

func mustOpenCorpus(t *testing.T, maxFileBytes int64, sources ...Source) *Corpus {
	t.Helper()
	corpus, err := OpenCorpus(t.Context(), sources, maxFileBytes)
	if err != nil {
		t.Fatal(err)
	}
	return corpus
}

func TestCorpusFiltersFiles(t *testing.T) {
	repo := gittest.New(t)
	repo.Stage(gittest.Regular, "empty", "")
	repo.Stage(gittest.Regular, "at the limit", strings.Repeat("x", 100))
	repo.Stage(gittest.Regular, "over the limit", strings.Repeat("x", 101))
	repo.Stage(gittest.Regular, "binary and over the limit", strings.Repeat("\x00", 101))
	repo.Stage(gittest.Regular, "NUL at the start", "\x00abc")
	repo.Stage(gittest.Regular, "NUL at the end", strings.Repeat("x", 99)+"\x00")
	repo.Stage(gittest.Regular, "not UTF-8", "caf\xe9")
	repo.Stage(gittest.Symlink, "link", "empty")
	repo.StageObject(gittest.Submodule, strings.Repeat("ab", 20), "sub")
	repo.CommitIndex()

	got := map[string]string{}
	skipped, err := mustOpenCorpus(t, 100, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"}).
		each(t.Context(), func(doc *trawlv1.Document) error {
			got[doc.Repo+":"+string(doc.Path)] = string(doc.Content)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"r:empty": "", "r:at the limit": strings.Repeat("x", 100), "r:not UTF-8": "caf\xe9",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if want := (Skipped{TooLarge: 2, Binary: 2, Symlinks: 1, Submodules: 1}); skipped != want {
		t.Errorf("skipped %+v, want %+v", skipped, want)
	}
}

func TestCorpusSkipsFilesWithLongLines(t *testing.T) {
	longest := strings.Repeat("x", 256<<10)
	repo := gittest.New(t)
	repo.Stage(gittest.Regular, "at the limit", longest)
	repo.Stage(gittest.Regular, "every line at the limit", longest+"\n"+longest+"\n"+longest+"\n")
	repo.Stage(gittest.Regular, "large but with short lines", strings.Repeat("a line\n", 100_000))
	repo.Stage(gittest.Regular, "only line too long", longest+"x")
	repo.Stage(gittest.Regular, "first line too long", longest+"x\nshort\n")
	repo.Stage(gittest.Regular, "middle line too long", "short\n"+longest+"x\nshort\n")
	repo.Stage(gittest.Regular, "last line too long", "short\n"+longest+"x")
	repo.Stage(gittest.Regular, "binary with a long line", longest+"x\x00")
	repo.CommitIndex()

	var got []string
	skipped, err := mustOpenCorpus(t, 1<<20, Source{Name: "r", Dir: repo.Dir, Rev: "HEAD"}).
		each(t.Context(), func(doc *trawlv1.Document) error {
			got = append(got, string(doc.Path))
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"at the limit", "every line at the limit", "large but with short lines"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if want := (Skipped{Binary: 1, LongLines: 4}); skipped != want {
		t.Errorf("skipped %+v, want %+v", skipped, want)
	}
}

func TestOpenCorpusRejectsBadInput(t *testing.T) {
	repo := gittest.New(t)
	repo.CommitIndex()
	source := func(name string) Source { return Source{Name: name, Dir: repo.Dir, Rev: "HEAD"} }

	for name, test := range map[string]struct {
		sources      []Source
		maxFileBytes int64
		want         string
	}{
		"no repositories":   {nil, 1, "no repositories"},
		"empty name":        {[]Source{source("")}, 1, `""`},
		"name leaves":       {[]Source{source("../up")}, 1, `"../up"`},
		"absolute name":     {[]Source{source("/etc")}, 1, `"/etc"`},
		"dot name":          {[]Source{source(".")}, 1, `"."`},
		"name with NUL":     {[]Source{source("a\x00b")}, 1, `"a\x00b"`},
		"name not UTF-8":    {[]Source{source("a\xff")}, 1, `"a\xff"`},
		"same name twice":   {[]Source{source("a"), source("b"), source("a")}, 1, `"a"`},
		"zero size limit":   {[]Source{source("a")}, 0, "between 1 and"},
		"huge size limit":   {[]Source{source("a")}, 1 << 40, "between 1 and"},
		"unknown revision":  {[]Source{{Name: "a", Dir: repo.Dir, Rev: "nope"}}, 1, `"nope"`},
		"unknown directory": {[]Source{{Name: "a", Dir: repo.Dir + "/nope", Rev: "HEAD"}}, 1, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := OpenCorpus(t.Context(), test.sources, test.maxFileBytes)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got error %v, want one containing %q", err, test.want)
			}
		})
	}
}
