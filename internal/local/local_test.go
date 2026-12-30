package local

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

const (
	idleVariable  = "TRAWL_TEST_IDLE"
	indexVariable = "TRAWL_TEST_INDEX"
	cacheVariable = "TRAWL_TEST_CACHE"
	shardVariable = "TRAWL_TEST_SHARD"
)

// The test program is also the server that it starts, as cmd/trawl is.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "serve" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM) // as the real one
		defer stop()
		idle, err := time.ParseDuration(os.Getenv(idleVariable))
		if err == nil {
			err = Serve(ctx, os.Args[2], Config{
				Cache: os.Getenv(cacheVariable),
				Serve: os.Args[:1],
				Index: os.Getenv(indexVariable),
				Shard: os.Getenv(shardVariable),
				Idle:  idle,
			})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func builtProgram(t *testing.T, name string) string {
	t.Helper()
	file, err := filepath.Abs(filepath.Join("..", "..", "build", name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Skipf("%s is not built; run `make engine` first", name)
	}
	return file
}

// newConfig returns a configuration with a cache of its own. Whatever still runs
// for it is stopped at the end of the test.
func newConfig(t *testing.T) Config {
	t.Helper()
	// Not t.TempDir(), which is too long for the path of a socket on macOS.
	cache, err := os.MkdirTemp("/tmp", "trawl")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Cache: cache,
		Serve: []string{os.Args[0], "serve"},
		Index: builtProgram(t, "trawl-index"),
		Shard: builtProgram(t, "trawl-shard"),
	}
	cfg.setServerEnv(t, time.Minute)
	t.Cleanup(func() {
		// t.Context() is over by now.
		if err := Stop(context.Background(), cfg); err != nil {
			t.Error("stopping the servers:", err)
		}
		if t.Failed() {
			logs, _ := filepath.Glob(filepath.Join(cache, "*", "log"))
			for _, file := range logs {
				text, _ := os.ReadFile(file)
				t.Logf("%s:\n%s", file, text)
			}
		}
		if err := os.RemoveAll(cache); err != nil {
			t.Error(err)
		}
	})
	return cfg
}

func (cfg Config) setServerEnv(t *testing.T, idle time.Duration) {
	t.Setenv(idleVariable, idle.String())
	t.Setenv(indexVariable, cfg.Index)
	t.Setenv(shardVariable, cfg.Shard)
	t.Setenv(cacheVariable, cfg.Cache)
}

func mustOpen(t *testing.T, cfg Config, dir string) *Project {
	t.Helper()
	p, err := Open(t.Context(), cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// find returns the matches as "path:line".
func find(t *testing.T, p *Project, pattern string) []string {
	t.Helper()
	answer, err := p.Search(t.Context(), api.Query{Pattern: pattern})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Incomplete {
		t.Errorf("incomplete answer: %+v", answer.Problems)
	}
	var found []string
	for _, f := range answer.Files {
		for _, l := range f.Lines {
			found = append(found, fmt.Sprintf("%s:%d", f.Path, l.Number))
		}
	}
	slices.Sort(found)
	return found
}

func checkFound(t *testing.T, p *Project, pattern string, want ...string) {
	t.Helper()
	if got := find(t, p, pattern); !slices.Equal(got, want) {
		t.Errorf("searching for %q: got %q, want %q", pattern, got, want)
	}
}

// running returns the one server that there is.
func running(t *testing.T, cfg Config) Status {
	t.Helper()
	all, err := List(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	all = slices.DeleteFunc(all, func(s Status) bool { return s.PID == 0 })
	if len(all) != 1 {
		t.Fatalf("got %d running servers, want 1: %+v", len(all), all)
	}
	return all[0]
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !check(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("still not the case after 10 s: %s", what)
		}
	}
}

func children(t *testing.T, pid int) []int {
	t.Helper()
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatal("pgrep:", err)
	}
	var pids []int
	for line := range strings.Lines(string(out)) {
		child, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, child)
	}
	return pids
}

func gone(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

func newRepo(t *testing.T) *gittest.Repo {
	repo := gittest.New(t)
	repo.Write("main.go", "package main\n\nfunc main() { greet() }\n")
	repo.Write("lib/greet.go", "package main\n\nfunc greet() {}\n")
	repo.CommitAll()
	return repo
}

func TestSearchesFromAnywhereInTheProject(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	checkFound(t, mustOpen(t, cfg, repo.Dir), "greet", "lib/greet.go:3", "main.go:3")
	checkFound(t, mustOpen(t, cfg, filepath.Join(repo.Dir, "lib")), `greet\(\) \{`, "lib/greet.go:3")
	running(t, cfg)
}

func TestNewCommitIsSearched(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	checkFound(t, p, "farewell")
	repo.Write("lib/greet.go", "package main\n\n\nfunc farewell() {}\n")
	repo.CommitAll()
	checkFound(t, p, "farewell", "lib/greet.go:4")
	checkFound(t, p, `greet\(\) \{\}`)
	repo.Git("checkout", "--quiet", "HEAD~1")
	checkFound(t, p, "farewell")
	running(t, cfg)
}

func TestProjectsAreKeptApart(t *testing.T) {
	cfg, first, second := newConfig(t), newRepo(t), gittest.New(t)
	second.Write("other.go", "greet\n")
	second.CommitAll()
	checkFound(t, mustOpen(t, cfg, first.Dir), "greet", "lib/greet.go:3", "main.go:3")
	checkFound(t, mustOpen(t, cfg, second.Dir), "greet", "other.go:1")
}

func TestChangedFilesAreNamed(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	for _, tc := range []struct{ changed, added []string }{{nil, nil}, {[]string{"main.go"}, []string{"new.go"}}} {
		for _, name := range append(tc.changed, tc.added...) {
			repo.Write(name, "func edited() {}\n")
		}
		answer, err := p.Search(t.Context(), api.Query{Pattern: "edited"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(answer.Changed, tc.changed) || !slices.Equal(answer.New, tc.added) || answer.NewFilesUnknown {
			t.Errorf("got changed files %q, new ones %q, unknown %v, want %+v", answer.Changed, answer.New, answer.NewFilesUnknown, tc)
		}
	}
}

func TestManyAtOnceStartOneServer(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			p, err := Open(t.Context(), cfg, repo.Dir)
			if err != nil {
				t.Error(err)
				return
			}
			answer, err := p.Search(t.Context(), api.Query{Pattern: "greet"})
			if err != nil {
				t.Error(err)
			} else if answer.Stats.LinesMatched != 2 || answer.Incomplete {
				t.Errorf("got %+v", answer)
			}
		})
	}
	wg.Wait()
	running(t, cfg)
}

func TestKilledServerLeavesNothingBehind(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	server := running(t, cfg).PID
	shards := children(t, server)
	if len(shards) == 0 {
		t.Fatal("the server has no shards")
	}
	if err := syscall.Kill(server, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the shards are gone", func() bool { return !slices.ContainsFunc(shards, func(pid int) bool { return !gone(pid) }) })

	checkFound(t, p, "greet", "lib/greet.go:3", "main.go:3")
	if now := running(t, cfg).PID; now == server {
		t.Error("the killed server is still listed")
	}
}

func TestKilledShardIsReplaced(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	for _, shard := range children(t, running(t, cfg).PID) {
		if err := syscall.Kill(shard, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		// Once the system has told the server.
		eventually(t, "the shard is gone", func() bool { return gone(shard) })
	}
	checkFound(t, p, "greet", "lib/greet.go:3", "main.go:3")
}

func TestStopsWhenIdle(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	cfg.setServerEnv(t, 300*time.Millisecond)
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	server := running(t, cfg).PID
	pids := append(children(t, server), server)
	eventually(t, "the server and its shards are gone", func() bool {
		return !slices.ContainsFunc(pids, func(pid int) bool { return !gone(pid) })
	})
	checkFound(t, p, "greet", "lib/greet.go:3", "main.go:3")
}

// Such as an agent that still uses one version, and a terminal with another.
func TestVersionsDoNotDisturbEachOther(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	first := mustOpen(t, cfg, repo.Dir)
	find(t, first, "greet")
	before := running(t, cfg).PID

	program, err := os.ReadFile(cfg.Index)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Index = filepath.Join(t.TempDir(), "trawl-index")
	if err := os.WriteFile(cfg.Index, program, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.setServerEnv(t, time.Minute)
	second := mustOpen(t, cfg, repo.Dir)
	for range 3 {
		checkFound(t, first, "greet", "lib/greet.go:3", "main.go:3")
		checkFound(t, second, "greet", "lib/greet.go:3", "main.go:3")
	}
	all, err := List(t.Context(), cfg)
	if err != nil || len(all) != 2 || (all[0].PID != before && all[1].PID != before) || all[0].PID*all[1].PID == 0 {
		t.Errorf("got %+v, %v, want a server for each version, one of them %d", all, err, before)
	}
}

// indexerThatFirst returns an indexer that runs a shell command once, before it
// starts to work.
func indexerThatFirst(t *testing.T, indexer, command string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "trawl-index")
	script := fmt.Sprintf("#!/bin/sh\nif mkdir '%s/once' 2>/dev/null; then\n%s\nfi\nexec '%s' \"$@\"\n", dir, command, indexer)
	if err := os.WriteFile(file, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestChangesDuringTheBuildAreNoticed(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	cfg.Index = indexerThatFirst(t, cfg.Index, fmt.Sprintf(`cd '%s'
		echo 'func meanwhile() {}' > late.go
		git add late.go
		git -c user.name=Test -c user.email=test@example.com commit --quiet --message=late
		echo 'func edited() {}' > main.go`, repo.Dir))
	cfg.setServerEnv(t, time.Minute)
	answer, err := mustOpen(t, cfg, repo.Dir).Search(t.Context(), api.Query{Pattern: "meanwhile"})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Stats.LinesMatched != 1 {
		t.Error("the commit was missed")
	}
	if !slices.Equal(answer.Changed, []string{"main.go"}) {
		t.Errorf("got changed files %q, want main.go", answer.Changed)
	}
}

// A search must not last as long as a rebase that makes hundreds of commits.
func TestSearchEndsWhileCommitsGoOn(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	builds := filepath.Join(t.TempDir(), "builds")
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
echo build >> '%s'
(cd '%s' && git -c user.name=Test -c user.email=test@example.com commit --quiet --allow-empty --message=more)
exec '%s' "$@"
`, builds, repo.Dir, cfg.Index)
	cfg.Index = filepath.Join(dir, "trawl-index")
	if err := os.WriteFile(cfg.Index, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.setServerEnv(t, time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	answer, err := mustOpen(t, cfg, repo.Dir).Search(ctx, api.Query{Pattern: "greet"})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Stats.LinesMatched != 2 {
		t.Errorf("got %d lines, want 2", answer.Stats.LinesMatched)
	}
	if text, err := os.ReadFile(builds); err != nil || strings.Count(string(text), "\n") < 2 {
		t.Errorf("got builds %q, %v, want more than one", text, err)
	}
}

// Someone, or a program that cleans up, may delete the cache at any time.
func TestDeletedCacheIsMadeAgain(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	// Another program than before, without a connection to the old server.
	check := func() {
		t.Helper()
		checkFound(t, mustOpen(t, cfg, repo.Dir), "greet", "lib/greet.go:3", "main.go:3")
	}
	check()
	old := running(t, cfg)
	if err := os.RemoveAll(old.dir); err != nil {
		t.Fatal(err)
	}
	check()
	if now := running(t, cfg); now.PID == old.PID {
		t.Fatal("there is no new server")
	}
	// The end of the old server must not take anything from the new one.
	if err := syscall.Kill(old.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the old server is gone", func() bool { return gone(old.PID) })
	check()
	if err := Clear(t.Context(), cfg); err != nil {
		t.Errorf("the new server cannot be stopped: %v", err)
	}
}

func TestLeftoversOfABuildAreDeleted(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	leftover := filepath.Join(p.dir, indexDir, ".building-123")
	if err := os.MkdirAll(filepath.Join(leftover, "index"), 0o700); err != nil {
		t.Fatal(err)
	}
	find(t, p, "greet")
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("got %v, want it to be gone", err)
	}
}

func TestDamagedIndexIsBuiltAgain(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	if err := Stop(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	segments, err := filepath.Glob(filepath.Join(cfg.Cache, "*", "index", "current", "*.seg"))
	if err != nil || len(segments) == 0 {
		t.Fatalf("got segments %q, %v", segments, err)
	}
	for _, segment := range segments {
		info, err := os.Stat(segment)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(segment, make([]byte, info.Size()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkFound(t, p, "greet", "lib/greet.go:3", "main.go:3")
}

func TestErrorsAreExplained(t *testing.T) {
	cfg := newConfig(t)
	search := func(dir, pattern string) error {
		p, err := Open(t.Context(), cfg, dir)
		if err == nil {
			_, err = p.Search(t.Context(), api.Query{Pattern: pattern})
		}
		return err
	}
	check := func(name string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got error %v, want one with %q", name, err, want)
		}
	}
	check("no repository", search(t.TempDir(), "x"), "not in a git repository")
	check("line break", search(newRepo(t).Dir, "a\nb"), "line break")
	if err := Clear(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	check("no commit", search(gittest.New(t).Dir, "x"), "has no commits yet")
	eventually(t, "no server is left that has nothing to search", func() bool {
		all, err := List(t.Context(), cfg)
		return err == nil && len(all) == 1 && all[0].PID == 0
	})
	check("invalid pattern", search(newRepo(t).Dir, "("), "missing )")

	broken := cfg
	broken.Index = "/usr/bin/false"
	broken.setServerEnv(t, time.Minute)
	cfg = broken
	check("indexer that fails", search(newRepo(t).Dir, "x"), "build index")
	cfg.Serve = []string{"/bin/sh", "-c", "echo out of luck >&2; exit 3"}
	check("server that does not start", search(newRepo(t).Dir, "x"), "out of luck")
	cfg.Cache = "/tmp/" + strings.Repeat("long/", 20)
	check("cache with a long name", search(newRepo(t).Dir, "x"), "TRAWL_CACHE")
}

func TestListAndClear(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	if all, err := List(t.Context(), cfg); err != nil || len(all) != 0 {
		t.Errorf("before any search: got %+v, %v", all, err)
	}
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	if s := running(t, cfg); s.Top != p.Top() || s.Bytes == 0 {
		t.Errorf("got %+v, want the index of %s", s, p.Top())
	}
	if err := Stop(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	all, err := List(t.Context(), cfg)
	if err != nil || len(all) != 1 || all[0].PID != 0 || all[0].Bytes == 0 {
		t.Errorf("after stopping: got %+v, %v, want one index without a server", all, err)
	}
	find(t, p, "greet")
	if err := Clear(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(cfg.Cache); err != nil || len(entries) != 0 {
		t.Errorf("after clearing: got %v, %v, want nothing left", entries, err)
	}
	checkFound(t, p, "greet", "lib/greet.go:3", "main.go:3")
}

// Only what this package made may be deleted, whatever else is in the directory.
func TestClearLeavesOtherFilesAlone(t *testing.T) {
	cfg := newConfig(t)
	other := filepath.Join(cfg.Cache, "photos", "cat.jpg")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Clear(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error(err)
	}
}

func TestUnusedIndexesAreDeleted(t *testing.T) {
	cfg, old, recent := newConfig(t), newRepo(t), newRepo(t)
	for _, repo := range []*gittest.Repo{old, recent} {
		find(t, mustOpen(t, cfg, repo.Dir), "greet")
	}
	if err := Stop(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-unusedFor - time.Hour)
	if err := os.Chtimes(filepath.Join(mustOpen(t, cfg, old.Dir).dir, lockFile), longAgo, longAgo); err != nil {
		t.Fatal(err)
	}
	find(t, mustOpen(t, cfg, recent.Dir), "greet")
	eventually(t, "only the other index is left", func() bool {
		all, err := List(t.Context(), cfg)
		return err == nil && len(all) == 1 && all[0].Top == mustOpen(t, cfg, recent.Dir).Top()
	})
}

// Others on the same machine must not be able to read the code.
func TestNobodyElseHasAccess(t *testing.T) {
	cfg, repo := newConfig(t), newRepo(t)
	p := mustOpen(t, cfg, repo.Dir)
	find(t, p, "greet")
	info, err := os.Stat(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("got mode %o, want 700", mode)
	}
	conn, err := net.Dial("unix", filepath.Join(p.dir, socketFile))
	if err != nil {
		t.Fatal("the socket is not in that directory:", err)
	}
	conn.Close()

	// The directory may be there already, with other permissions.
	if err := Clear(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(p.dir, 0o700), os.Chmod(p.dir, 0o777)); err != nil {
		t.Fatal(err)
	}
	find(t, p, "greet")
	if info, err := os.Stat(p.dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("got %v, %v, want mode 700", info.Mode(), err)
	}
	if err := os.Chmod(cfg.Cache, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Search(t.Context(), api.Query{Pattern: "greet"}); err == nil || !strings.Contains(err.Error(), "TRAWL_CACHE") {
		t.Errorf("got error %v for a cache that others can write to", err)
	}
	if err := os.Chmod(cfg.Cache, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestNeedsLineBreak(t *testing.T) {
	for pattern, want := range map[string]bool{
		"a\nb": true, `a\nb`: true, `a\n+b`: true, `(a|b)\n`: true, `a\n|\nb`: true, `a[\n]b`: true, `(?:\n){2}`: true, `a\x0ab`: true,
		"ab": false, `a\n?b`: false, `a[^\n]b`: false, `a|b\n`: false, `a\s*b`: false, `a\sb`: false, `a\\nb`: false, `a$`: false, "(": false, `\r`: false, `(?:\n){0,2}`: false,
	} {
		if got := needsLineBreak(api.Query{Pattern: pattern}); got != want {
			t.Errorf("%q: got %v, want %v", pattern, got, want)
		}
	}
	if needsLineBreak(api.Query{Pattern: `a\nb`, Literal: true}) || !needsLineBreak(api.Query{Pattern: "a\nb", Literal: true}) {
		t.Error("plain text is taken for a regular expression")
	}
}
