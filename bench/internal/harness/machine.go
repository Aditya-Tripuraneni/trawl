package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Setup records what a result was measured on.
type Setup struct {
	Date     string `json:"date"`
	Commit   string `json:"commit"` // of Trawl
	Modified bool   `json:"modified"`
	CPU      string `json:"cpu"`
	Cores    int    `json:"cores"`
	RAMBytes int64  `json:"ram_bytes"`
	OS       string `json:"os"`
	Go       string `json:"go"`
}

// DescribeSetup collects a Setup. root is Trawl's repository.
func DescribeSetup(root string) (Setup, error) {
	s := Setup{
		Date:  time.Now().Format("2006-01-02"),
		Cores: runtime.NumCPU(),
		Go:    runtime.Version(),
	}
	commit, err := command("git", "-C", root, "rev-parse", "HEAD")
	if err != nil {
		return s, err
	}
	s.Commit = commit
	// Results of the run so far do not make it another version.
	status, err := command("git", "-C", root, "status", "--porcelain", "--", ".", ":!bench/results")
	if err != nil {
		return s, err
	}
	s.Modified = status != ""
	return s, describeMachine(&s)
}

func describeMachine(s *Setup) error {
	switch runtime.GOOS {
	case "darwin":
		cpu, err1 := command("sysctl", "-n", "machdep.cpu.brand_string")
		ram, err2 := command("sysctl", "-n", "hw.memsize")
		version, err3 := command("sw_vers", "-productVersion")
		s.CPU, s.OS = cpu, "macOS "+version+" "+runtime.GOARCH
		var err4 error
		s.RAMBytes, err4 = strconv.ParseInt(ram, 10, 64)
		return errors.Join(err1, err2, err3, err4)
	case "linux":
		cpuinfo, err := os.ReadFile("/proc/cpuinfo")
		if err != nil {
			return err
		}
		s.CPU = colonField(string(cpuinfo), "model name")
		if s.CPU == "" {
			s.CPU = "unknown " + runtime.GOARCH // Arm kernels do not say
		}
		meminfo, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return err
		}
		kb, err := strconv.ParseInt(strings.TrimSuffix(colonField(string(meminfo), "MemTotal"), " kB"), 10, 64)
		if err != nil {
			return fmt.Errorf("/proc/meminfo: %w", err)
		}
		s.RAMBytes = kb * 1024
		kernel, err := command("uname", "-sr")
		s.OS = kernel + " " + runtime.GOARCH
		return err
	}
	return fmt.Errorf("cannot describe a %s machine", runtime.GOOS)
}

// colonField finds "key : value" in the style of /proc files.
func colonField(text, key string) string {
	for line := range strings.Lines(text) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func command(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ModuleVersion returns the version of the module that a Go program was built
// from.
func ModuleVersion(program string) (string, error) {
	out, err := command("go", "version", "-m", program)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) >= 3 && f[0] == "mod" {
			return f[2], nil
		}
	}
	return "", fmt.Errorf("%s does not record its module version", program)
}

// RequireRelease refuses to go on if the C++ engine was not built with
// optimization, because its numbers would mean nothing.
func RequireRelease(root string) error {
	cache, err := os.ReadFile(filepath.Join(root, "build", "CMakeCache.txt"))
	if err != nil {
		return fmt.Errorf("cannot tell how the engine was built: %w", err)
	}
	for line := range strings.Lines(string(cache)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "CMAKE_BUILD_TYPE:STRING="); ok {
			if value != "Release" {
				return fmt.Errorf("the engine in build/ is a %q build; run make engine", value)
			}
			return nil
		}
	}
	return errors.New("build/CMakeCache.txt names no build type; run make engine")
}

// Root finds Trawl's repository from the current directory.
func Root() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "proto", "trawl", "v1", "trawl.proto")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run this inside the trawl repository")
		}
		dir = parent
	}
}

// Main runs a benchmark program: it cancels the context on Ctrl-C or SIGTERM so
// that run can clean up, and turns an error into a message and exit status 1.
func Main(name string, run func(context.Context) error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}
