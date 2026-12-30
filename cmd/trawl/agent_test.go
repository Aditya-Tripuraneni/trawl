package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentSearchesItsProject(t *testing.T) {
	repo := newProject(t)
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: exec.Command(os.Args[0], "-mcp")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	search := func(arguments map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "search", Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result.Content[0].(*mcp.TextContent).Text, result.IsError
	}

	text, failed := search(map[string]any{"pattern": `greet\(\)`})
	if failed || !strings.HasPrefix(text, "2 matching lines in 2 files, all shown.") || !strings.Contains(text, "\nlib/greet.go\n3: func greet() {}\n") {
		t.Errorf("failed %v, got\n%s", failed, text)
	}
	elsewhere := t.TempDir()
	if text, failed := search(map[string]any{"pattern": "x", "directory": elsewhere}); !failed || !strings.Contains(text, "not in a git repository") {
		t.Errorf("failed %v, got\n%s", failed, text)
	}
	if text, failed := search(map[string]any{"pattern": "main", "directory": filepath.Join(repo.Dir, "lib")}); failed || !strings.Contains(text, "\nmain.go\n") {
		t.Errorf("failed %v, got\n%s", failed, text)
	}
	if text, failed := search(map[string]any{"pattern": "main", "directory": "lib"}); !failed || !strings.Contains(text, "absolute") {
		t.Errorf("relative directory: failed %v, got\n%s", failed, text)
	}
}

// fakeAgents puts programs called claude and codex into PATH and nothing else.
// They write their arguments to a file, and know a server called trawl if the
// file known exists.
func fakeAgents(t *testing.T) (home, log, known string) {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	log, known = filepath.Join(home, "log"), filepath.Join(home, "known")
	for _, name := range []string{"claude", "codex"} {
		script := "#!/bin/sh\nif [ \"$2\" = get ]; then [ -e '" + known + "' ]; exit; fi\necho " + name + " \"$@\" >> '" + log + "'\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return home, log, known
}

func setUp(t *testing.T, home, answer string) string {
	t.Helper()
	var out bytes.Buffer
	if err := connectAgents(t.Context(), home, "/opt/trawl", strings.NewReader(answer), &out); err != nil {
		t.Fatalf("%v after\n%s", err, &out)
	}
	return out.String()
}

func read(t *testing.T, file string) string {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(text)
}

func TestSetupConnectsAgents(t *testing.T) {
	home, log, _ := fakeAgents(t)
	cursor := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.Mkdir(filepath.Dir(cursor), 0o755); err != nil {
		t.Fatal(err)
	}
	const before = `{"mcpServers": {"other": {"url": "https://example.com/?a=1&b=2"}}, "big": 12345678901234567890}`
	if err := os.WriteFile(cursor, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	// Nothing may happen without a yes.
	for _, answer := range []string{"", "\n", "n\n", "no\n"} {
		out := setUp(t, home, answer)
		if read(t, log) != "" || read(t, cursor) != before {
			t.Fatalf("answer %q changed something", answer)
		}
		if !strings.Contains(out, "claude mcp add") || !strings.Contains(out, cursor) || !strings.Contains(out, "Nothing was changed") {
			t.Errorf("answer %q: got\n%s", answer, out)
		}
	}

	setUp(t, home, "y\n")
	want := "claude mcp add --scope user trawl -- /opt/trawl -mcp\ncodex mcp add trawl -- /opt/trawl -mcp\n"
	if got := read(t, log); got != want {
		t.Errorf("got commands\n%s\nwant\n%s", got, want)
	}
	var config struct {
		Servers map[string]struct {
			Command, URL string
			Args         []string
		} `json:"mcpServers"`
		Big json.Number
	}
	if err := json.Unmarshal([]byte(read(t, cursor)), &config); err != nil {
		t.Fatal(err)
	}
	if s := config.Servers["trawl"]; s.Command != "/opt/trawl" || len(s.Args) != 1 || s.Args[0] != "-mcp" {
		t.Errorf("got %+v", config)
	}
	if config.Servers["other"].URL != "https://example.com/?a=1&b=2" || config.Big != "12345678901234567890" {
		t.Errorf("other settings were lost: %s", read(t, cursor))
	}
	if info, err := os.Stat(cursor); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got mode %v, %v, want the 600 it had", info.Mode(), err)
	}
}

func TestSetupLeavesConnectedAgentsAlone(t *testing.T) {
	home, log, known := fakeAgents(t)
	if err := os.WriteFile(known, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := setUp(t, home, "y\n"); !strings.Contains(out, "already") || read(t, log) != "" {
		t.Errorf("ran %q and said\n%s", read(t, log), out)
	}
}

func TestSetupWithoutAgents(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if out := setUp(t, t.TempDir(), "y\n"); !strings.Contains(out, `"mcpServers"`) || !strings.Contains(out, "/opt/trawl") {
		t.Errorf("does not say how to connect one by hand:\n%s", out)
	}
}

// Settings with comments, which JSON does not have, must not be damaged.
func TestSetupDoesNotTouchWhatItCannotRead(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	cursor := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.Mkdir(filepath.Dir(cursor), 0o755); err != nil {
		t.Fatal(err)
	}
	const before = "{ // mine\n}"
	if err := os.WriteFile(cursor, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := connectAgents(t.Context(), home, "/opt/trawl", strings.NewReader("y\n"), &out); err == nil {
		t.Errorf("no error, but\n%s", &out)
	}
	if got := read(t, cursor); got != before {
		t.Errorf("the settings are now %q", got)
	}
}

func TestVersion(t *testing.T) {
	if exit, stdout, _ := runHere(t, "-version"); exit != 0 || !strings.HasPrefix(stdout, "trawl ") {
		t.Errorf("exit %d, output %q", exit, stdout)
	}
}
