package programs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	const name = "trawl-index"
	program := func(dir string) string {
		file := filepath.Join(dir, name)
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
	if got, err := FindNextTo(self, name); err == nil || !strings.Contains(err.Error(), siblingDir) {
		t.Errorf("got %q, error %v, want an error that says where it looked", got, err)
	}
	inPath := program(pathDir)
	if got, err := FindNextTo(self, name); err != nil || got != inPath {
		t.Errorf("got %q, error %v, want %q from PATH", got, err, inPath)
	}
	sibling := program(siblingDir)
	for _, executable := range []string{self, link} {
		if got, err := FindNextTo(executable, name); err != nil || got != sibling {
			t.Errorf("got %q, error %v, want %q next to the program", got, err, sibling)
		}
	}
}
