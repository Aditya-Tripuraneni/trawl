package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Aditya-Tripuraneni/trawl/internal/agent"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/local"
)

// version is set when a release is built.
var version string

func versionName() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return cmp.Or(version, info.Main.Version, "unknown")
	}
	return cmp.Or(version, "unknown")
}

// serveAgent answers the agent that started this program, until it closes stdin.
func serveAgent(ctx context.Context) error {
	cfg, err := projectConfig()
	if err != nil {
		return err
	}
	search := func(ctx context.Context, dir string, q api.Query) (string, *local.Answer, error) {
		if dir == "" {
			var err error
			if dir, err = os.Getwd(); err != nil {
				return "", nil, err
			}
		}
		if !filepath.IsAbs(dir) {
			return "", nil, fmt.Errorf("directory %q is not an absolute path", dir)
		}
		project, err := local.Open(ctx, cfg, dir)
		if err != nil {
			return "", nil, err
		}
		defer project.Close()
		answer, err := project.Search(ctx, q)
		return project.Top(), answer, err
	}
	return agent.NewServer(search, versionName()).Run(ctx, &mcp.StdioTransport{})
}

// codingAgent is a program that can be told to search with this one.
type codingAgent struct {
	name      string
	plan      string // what connect does, for the user to agree to
	connected func(context.Context) bool
	connect   func(context.Context) error
}

// installedAgents returns those that the user seems to have.
func installedAgents(home, self string) []codingAgent {
	var agents []codingAgent
	// These have a command for it.
	for _, a := range []struct {
		name string
		add  []string
	}{
		{"Claude Code", []string{"claude", "mcp", "add", "--scope", "user", "trawl", "--", self, "-mcp"}},
		{"Codex", []string{"codex", "mcp", "add", "trawl", "--", self, "-mcp"}},
	} {
		program, err := exec.LookPath(a.add[0])
		if err != nil {
			continue
		}
		agents = append(agents, codingAgent{
			name: a.name,
			plan: "runs " + strings.Join(a.add, " "),
			connected: func(ctx context.Context) bool {
				return exec.CommandContext(ctx, program, "mcp", "get", "trawl").Run() == nil
			},
			connect: func(ctx context.Context) error {
				if out, err := exec.CommandContext(ctx, program, a.add[1:]...).CombinedOutput(); err != nil {
					return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
				}
				return nil
			},
		})
	}
	cursor := filepath.Join(home, ".cursor")
	if info, err := os.Stat(cursor); err == nil && info.IsDir() {
		settings := filepath.Join(cursor, "mcp.json")
		agents = append(agents, codingAgent{
			name: "Cursor",
			plan: "adds trawl to " + settings,
			connected: func(context.Context) bool {
				_, servers, err := readSettings(settings)
				return err == nil && servers["trawl"] != nil
			},
			connect: func(context.Context) error { return addToSettings(settings, self) },
		})
	}
	return agents
}

// connectAgents lets the coding agents on this machine search with the program at
// self, if the user agrees.
func connectAgents(ctx context.Context, home, self string, in io.Reader, out io.Writer) error {
	var missing []codingAgent
	for _, a := range installedAgents(home, self) {
		if a.connected(ctx) {
			fmt.Fprintf(out, "%s is already connected.\n", a.name)
		} else {
			missing = append(missing, a)
		}
	}
	defer func() {
		entry, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"trawl": serverEntry(self)}})
		fmt.Fprintf(out, "\nTo connect another agent, add this to its MCP settings:\n  %s\n", entry)
	}()
	if len(missing) == 0 {
		return nil
	}
	fmt.Fprintf(out, "This lets your coding agents search with trawl:\n\n")
	for _, a := range missing {
		fmt.Fprintf(out, "  %-11s  %s\n", a.name, a.plan)
	}
	fmt.Fprintf(out, "\nGo ahead? [y/N] ")
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		fmt.Fprintln(out, "Nothing was changed.")
		return nil
	}
	var errs []error
	for _, a := range missing {
		if err := a.connect(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.name, err))
			continue
		}
		fmt.Fprintf(out, "%s is connected. If it is running, start it again.\n", a.name)
	}
	return errors.Join(errs...)
}

func serverEntry(self string) any {
	return map[string]any{"command": self, "args": []string{"-mcp"}}
}

// readSettings reads a file in the format of Cursor. Without a file, the settings
// are empty. Values stay as they are written.
func readSettings(file string) (settings, servers map[string]json.RawMessage, err error) {
	settings, servers = map[string]json.RawMessage{}, map[string]json.RawMessage{}
	text, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return settings, servers, nil
	}
	if err == nil {
		err = json.Unmarshal(text, &settings)
	}
	if err == nil && settings["mcpServers"] != nil {
		err = json.Unmarshal(settings["mcpServers"], &servers)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read %s, so it is left as it is: %w", file, err)
	}
	return settings, servers, nil
}

func addToSettings(file, self string) error {
	settings, servers, err := readSettings(file)
	if err != nil {
		return err
	}
	if servers["trawl"], err = json.Marshal(serverEntry(self)); err != nil {
		return err
	}
	if settings["mcpServers"], err = json.Marshal(servers); err != nil {
		return err
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(settings); err != nil {
		return err
	}
	return replaceFile(file, text.Bytes())
}

// replaceFile never leaves half a file behind.
func replaceFile(file string, text []byte) error {
	mode := fs.FileMode(0o600)
	if target, err := filepath.EvalSymlinks(file); err == nil {
		file = target // keeps a link to a file that is managed elsewhere
	}
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	temp, err := os.CreateTemp(filepath.Dir(file), ".mcp-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(text)
	if err = errors.Join(err, temp.Chmod(mode), temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), file)
}

// lastingPath returns the path by which to start this program also after an
// update. A package manager puts each version into another directory, and links to
// it from one that is in PATH.
func lastingPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if link, err := exec.LookPath("trawl"); err == nil {
		a, errA := os.Stat(self)
		b, errB := os.Stat(link)
		if errA == nil && errB == nil && os.SameFile(a, b) {
			return filepath.Abs(link)
		}
	}
	return self, nil
}
