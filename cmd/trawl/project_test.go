package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

// The command starts itself as the server of a project, and agents start it, which
// in tests is the test program.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == serveProject || os.Args[1] == "-mcp") {
		main()
		return
	}
	os.Exit(m.Run())
}

// newProject makes a project, and the current directory a directory in it.
func newProject(t *testing.T) *gittest.Repo {
	t.Helper()
	build, err := filepath.Abs("../../build")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(build, "trawl-shard")); err != nil {
		t.Skip("the engine is not built; run `make engine` first")
	}
	t.Setenv("PATH", build+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TRAWL_SERVER", "")
	cache, err := os.MkdirTemp("/tmp", "trawl") // short enough for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRAWL_CACHE", cache)
	t.Cleanup(func() {
		var errs bytes.Buffer
		if run(context.Background(), []string{"-clear"}, &errs, &errs, false) != 0 {
			t.Errorf("clearing: %s", &errs)
		}
		if err := os.Remove(cache); err != nil {
			t.Error(err)
		}
	})
	repo := gittest.New(t)
	repo.Write("main.go", "package main\n\nfunc main() { greet() }\n")
	repo.Write("lib/greet.go", "package main\n\nfunc greet() {}\n")
	repo.CommitAll()
	t.Chdir(filepath.Join(repo.Dir, "lib"))
	return repo
}

func runHere(t *testing.T, args ...string) (exit int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	exit = run(t.Context(), args, &out, &errs, false)
	return exit, out.String(), errs.String()
}

func TestSearchesTheProjectOfTheCurrentDirectory(t *testing.T) {
	newProject(t)
	exit, stdout, stderr := runHere(t, "greet")
	// Paths can be opened from where the user is.
	got := slices.Sorted(strings.Lines(stdout))
	if want := []string{"../main.go:3:func main() { greet() }\n", "greet.go:3:func greet() {}\n"}; exit != 0 || !slices.Equal(got, want) {
		t.Errorf("exit %d, output %q, want the lines %q", exit, got, want)
	}
	if stderr != "" && !strings.Contains(stderr, "building an index") {
		t.Errorf("stderr %q", stderr)
	}
	if exit, stdout, stderr := runHere(t, "nowhere to be found"); exit != 1 || stdout != "" || stderr != "" {
		t.Errorf("no match: exit %d, output %q, stderr %q", exit, stdout, stderr)
	}
	if exit, _, stderr := runHere(t, "("); exit != 2 || !strings.Contains(stderr, "missing )") {
		t.Errorf("invalid pattern: exit %d, stderr %q", exit, stderr)
	}
}

func TestSaysWhichFilesChanged(t *testing.T) {
	repo := newProject(t)
	repo.Write("main.go", "package main\n")
	const changed = "trawl: 1 file changed since the last commit, and was searched as it was then: ../main.go\n"
	if _, _, stderr := runHere(t, "greet"); !strings.HasSuffix(stderr, changed) {
		t.Errorf("stderr %q, want %q", stderr, changed)
	}
	for _, name := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
		repo.Write("lib/"+name, "package lib\n")
	}
	_, stdout, stderr := runHere(t, "-json", "greet")
	if want := changed + "trawl: 5 new files were not searched, because they are not committed: a.go, b.go, c.go and 2 more\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	var answer struct {
		Changed, New []string
		Stats        struct {
			Lines int `json:"lines_matched"`
		}
	}
	if err := json.Unmarshal([]byte(stdout), &answer); err != nil || len(answer.Changed) != 1 || len(answer.New) != 5 || answer.Stats.Lines != 2 {
		t.Errorf("got %+v, %v from %q", answer, err, stdout)
	}
}

func TestStatusStopClear(t *testing.T) {
	repo := newProject(t)
	if exit, stdout, _ := runHere(t, "-status"); exit != 0 || !strings.Contains(stdout, "no indexes") {
		t.Errorf("before any search: exit %d, output %q", exit, stdout)
	}
	runHere(t, "greet")
	name := filepath.Base(repo.Dir)
	for _, step := range []struct{ option, want string }{{"", "running"}, {"-stop", "stopped"}} {
		if step.option != "" {
			if exit, _, stderr := runHere(t, step.option); exit != 0 {
				t.Errorf("%s: exit %d, %s", step.option, exit, stderr)
			}
		}
		if exit, stdout, _ := runHere(t, "-status"); exit != 0 || !strings.Contains(stdout, name) || !strings.Contains(stdout, step.want) {
			t.Errorf("after %q: exit %d, output %q, want %q", step.option, exit, stdout, step.want)
		}
	}
	runHere(t, "-clear")
	if _, stdout, _ := runHere(t, "-status"); !strings.Contains(stdout, "no indexes") {
		t.Errorf("after clearing: %q", stdout)
	}
}

func TestOutsideOfAProject(t *testing.T) {
	newProject(t)
	t.Chdir(t.TempDir())
	if exit, _, stderr := runHere(t, "x"); exit != 2 || !strings.Contains(stderr, "not in a git repository") || !strings.Contains(stderr, "-server") {
		t.Errorf("exit %d, stderr %q", exit, stderr)
	}
}

func TestSaysHowToSearchForPlainText(t *testing.T) {
	newProject(t)
	if _, _, stderr := runHere(t, "greet("); !strings.Contains(stderr, "-F") {
		t.Errorf("stderr %q does not mention -F", stderr)
	}
	if _, _, stderr := runHere(t, "-F", "-file", "(", "greet("); strings.Contains(stderr, "-F") {
		t.Errorf("stderr %q mentions -F, which was given", stderr)
	}
}

func TestOptionsForServersOnly(t *testing.T) {
	newProject(t)
	if exit, _, stderr := runHere(t, "-repo", "linux", "x"); exit != 2 || !strings.Contains(stderr, "-server") {
		t.Errorf("exit %d, stderr %q", exit, stderr)
	}
}
