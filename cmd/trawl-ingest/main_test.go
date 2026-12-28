package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/gitsrc/gittest"
)

const hangEnv = "TRAWL_FAKE_INDEXER_HANGS"

// The tests run copies of the test binary under the names of the real
// programs, which it then acts as.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "trawl-ingest":
		main()
	case "trawl-index":
		if err := fakeIndexer(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		os.Exit(m.Run())
	}
}

// fakeIndexer keeps its input as the segment. If told to hang, it instead
// leaves its process id for the test to find.
func fakeIndexer(file string) error {
	if os.Getenv(hangEnv) != "" {
		if err := os.WriteFile(file+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			return err
		}
		if err := os.Rename(file+".tmp", file+".pid"); err != nil {
			return err
		}
		time.Sleep(time.Minute)
		return errors.New("was not stopped")
	}
	out, err := os.Create(file)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, os.Stdin); err != nil {
		return err
	}
	return out.Close()
}

// install returns the path of a trawl-ingest that has a trawl-index next to it.
func install(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"trawl-ingest", "trawl-index"} {
		if err := os.WriteFile(filepath.Join(dir, name), program, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return filepath.Join(dir, "trawl-ingest")
}

func TestCommand(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", "hello")
	repo.Write("b.bin", "\x00")
	repo.Write("c.min.js", strings.Repeat("x", 256<<10+1))
	repo.CommitAll()
	out, export := filepath.Join(t.TempDir(), "index"), filepath.Join(t.TempDir(), "corpus")

	cmd := exec.Command(install(t), "--repo", "r="+repo.Dir+"@main", "--shards", "2", "--out", out, "--export", export)
	log, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	for _, name := range []string{"manifest.json", "shard-000.seg", "shard-001.seg"} {
		if _, err := os.Stat(filepath.Join(out, "current", name)); err != nil {
			t.Error(err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(export, "r", "a.txt")); err != nil || string(got) != "hello" {
		t.Errorf("exported %q, error %v", got, err)
	}
	for _, want := range []string{"files=1 bytes=5", "skipped.binary=1", "skipped.long_lines=1", "seconds="} {
		if got := strings.Count(string(log), want); got != 2 {
			t.Errorf("%q is in the log %d times, want once each for the index and the export:\n%s", want, got, log)
		}
	}
}

func TestExitStatus(t *testing.T) {
	program := install(t)
	repo := gittest.New(t)
	repo.CommitIndex()
	source := "r=" + repo.Dir
	for _, test := range []struct {
		args   []string
		status int
		stdout string
		stderr string
	}{
		{[]string{"--help"}, 0, "Usage: trawl-ingest", ""},
		{[]string{"--out", "x"}, 2, "", "--repo"},
		{[]string{"--repo", source + "@nope", "--out", t.TempDir()}, 1, "", "nope"},
		{[]string{"--repo", source, "--out", t.TempDir(), "--indexer", "/no/such/indexer"}, 1, "", "/no/such/indexer"},
	} {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(program, test.args...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.Run()
		if got := cmd.ProcessState.ExitCode(); got != test.status {
			t.Errorf("%q: exit status %d, want %d", test.args, got, test.status)
		}
		if !strings.Contains(stdout.String(), test.stdout) || !strings.Contains(stderr.String(), test.stderr) {
			t.Errorf("%q: got stdout %q and stderr %q, want them to contain %q and %q",
				test.args, stdout.String(), stderr.String(), test.stdout, test.stderr)
		}
	}
}

func TestInterruptCleansUp(t *testing.T) {
	repo := gittest.New(t)
	repo.Write("a.txt", "hello")
	repo.CommitAll()
	out := t.TempDir()
	cmd := exec.Command(install(t), "--repo", "r="+repo.Dir, "--shards", "1", "--out", out)
	cmd.Env = append(os.Environ(), hangEnv+"=1")
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() }) // in case the test fails early

	indexer := waitForPid(t, filepath.Join(out, ".building-*", "*", "shard-000.seg.pid"))
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if got := cmd.ProcessState.ExitCode(); got != 130 {
		t.Errorf("exit status %d, want 130; log:\n%s", got, log.String())
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) > 0 {
		t.Errorf("left %v in the output directory (error %v)", entries, err)
	}
	if err := syscall.Kill(indexer, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the indexer is still there (error %v)", err)
	}
}

// waitForPid waits for a file that holds a process id.
func waitForPid(t *testing.T, pattern string) int {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			continue
		}
		data, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	t.Fatalf("nothing matches %s", pattern)
	return 0
}
