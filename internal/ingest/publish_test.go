package ingest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// volume is what deploy/k8s/base/ingest.sh publishes indexes to.
type volume struct {
	t   *testing.T
	dir string
}

// publish runs the script on a new index with one segment.
func (v volume) publish(generation string) error {
	v.t.Helper()
	work := v.t.TempDir()
	built := filepath.Join(work, "index", generation)
	if err := os.MkdirAll(built, 0o755); err != nil {
		v.t.Fatal(err)
	}
	for _, name := range []string{"manifest.json", "shard-000.seg"} {
		if err := os.WriteFile(filepath.Join(built, name), []byte(name+" of "+generation), 0o644); err != nil {
			v.t.Fatal(err)
		}
	}
	if err := os.Symlink(generation, filepath.Join(work, "index", "current")); err != nil {
		v.t.Fatal(err)
	}
	cmd := exec.Command("sh", "../../deploy/k8s/base/ingest.sh", "publish")
	cmd.Env = append(os.Environ(), "WORK="+work, "INDEX="+v.dir)
	log, err := cmd.CombinedOutput()
	v.t.Logf("publish %s: %v\n%s", generation, err, log)
	return err
}

func (v volume) mustPublish(generation string) {
	v.t.Helper()
	if err := v.publish(generation); err != nil {
		v.t.Fatal(err)
	}
}

// check checks which generations the volume names and that both are complete.
func (v volume) check(current, previous string) {
	v.t.Helper()
	for name, want := range map[string]string{"CURRENT": current, "PREVIOUS": previous} {
		content, err := os.ReadFile(filepath.Join(v.dir, name))
		if err != nil && !os.IsNotExist(err) {
			v.t.Fatal(err)
		}
		if got := strings.TrimSpace(string(content)); got != want {
			v.t.Errorf("%s is %q, want %q", name, got, want)
		}
		if want == "" {
			continue
		}
		segment, err := os.ReadFile(filepath.Join(v.dir, want, "shard-000.seg"))
		if err != nil || string(segment) != "shard-000.seg of "+want {
			v.t.Errorf("the segment of %s holds %q, error %v", want, segment, err)
		}
	}
}

const (
	genA = "aaaaaaaaaaaaaaaa"
	genB = "bbbbbbbbbbbbbbbb"
	genC = "cccccccccccccccc"
)

func TestPublishKeepsTwoGenerations(t *testing.T) {
	v := volume{t, t.TempDir()}
	for _, name := range []string{"lost+found", "sixteen letters."} {
		if err := os.Mkdir(filepath.Join(v.dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	v.mustPublish(genA)
	v.check(genA, "")
	v.mustPublish(genB)
	v.check(genB, genA)
	v.mustPublish(genB) // as when the Job is retried
	v.check(genB, genA)
	v.mustPublish(genC)
	v.check(genC, genB)
	checkEntries(t, v.dir, "CURRENT", "PREVIOUS", genB, genC, "lost+found", "sixteen letters.")
	v.mustPublish(genB) // back to the one before
	v.check(genB, genC)
	v.mustPublish(genA) // back to one that is gone
	v.check(genA, genB)
}

// Pods may be copying from a generation that is there already.
func TestPublishDoesNotWriteToACompleteGeneration(t *testing.T) {
	v := volume{t, t.TempDir()}
	v.mustPublish(genA)
	segment := filepath.Join(v.dir, genA, "shard-000.seg")
	before, err := os.Stat(segment)
	if err != nil {
		t.Fatal(err)
	}
	v.mustPublish(genB)
	v.mustPublish(genA)
	if after, err := os.Stat(segment); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the segment was written again (error %v)", err)
	}
}

func TestPublishFinishesWhatWasInterrupted(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to files that are read-only")
	}
	v := volume{t, t.TempDir()}
	v.mustPublish(genA)
	v.mustPublish(genB)

	t.Log("while copying")
	partial := filepath.Join(v.dir, genC)
	if err := os.Mkdir(partial, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partial, "shard-000.seg"), []byte("shard"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Log("before naming it")
	current := filepath.Join(v.dir, "CURRENT")
	if err := os.Chmod(current, 0o444); err != nil {
		t.Fatal(err)
	}
	if v.publish(genC) == nil {
		t.Fatal("CURRENT was written although it is read-only")
	}
	v.check(genB, genB)
	checkEntries(t, v.dir, "CURRENT", "PREVIOUS", genA, genB, genC)

	if err := os.Chmod(current, 0o644); err != nil {
		t.Fatal(err)
	}
	v.mustPublish(genC)
	v.check(genC, genB)
	checkEntries(t, v.dir, "CURRENT", "PREVIOUS", genB, genC)

	t.Log("while writing CURRENT")
	if err := os.Truncate(current, 0); err != nil {
		t.Fatal(err)
	}
	v.mustPublish(genC)
	v.check(genC, genB)

	t.Log("while deleting")
	if err := os.WriteFile(current, []byte(genB+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(partial, "shard-000.seg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(partial, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	v.mustPublish(genC)
	v.check(genC, genB)
}
