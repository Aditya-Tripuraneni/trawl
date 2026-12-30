package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/local"
	"github.com/Aditya-Tripuraneni/trawl/internal/programs"
)

// serveProject as the first argument makes this program the server of the project
// that the second one names. Only this program itself uses it.
const serveProject = "-serve-project"

func projectConfig() (local.Config, error) {
	cfg := local.Config{Cache: os.Getenv("TRAWL_CACHE"), Idle: 30 * time.Minute}
	if cfg.Cache == "" {
		caches, err := os.UserCacheDir()
		if err != nil {
			return cfg, fmt.Errorf("%w; set TRAWL_CACHE to a directory for the indexes", err)
		}
		cfg.Cache = filepath.Join(caches, "trawl")
	}
	// The server has another current directory.
	cache, err := filepath.Abs(cfg.Cache)
	if err != nil {
		return cfg, err
	}
	cfg.Cache = cache
	self, err := os.Executable()
	if err != nil {
		return cfg, err
	}
	cfg.Serve = []string{self, serveProject}
	if cfg.Index, err = programs.Find("trawl-index"); err != nil {
		return cfg, err
	}
	cfg.Shard, err = programs.Find("trawl-shard")
	return cfg, err
}

// runProjectServer returns the exit status.
func runProjectServer(top string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := projectConfig()
	if err == nil {
		err = local.Serve(ctx, top, cfg)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitError
	}
	return 0
}

// searchProject searches the project that the current directory is in, and
// prints what it finds.
func searchProject(ctx context.Context, opts *options, stdout, stderr io.Writer, color bool) (*api.SearchResponse, error) {
	if opts.query.Repo != "" {
		return nil, errors.New("-repo is for servers with several repositories; use it with -server")
	}
	cfg, err := projectConfig()
	if err != nil {
		return nil, err
	}
	here, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	project, err := local.Open(ctx, cfg, here)
	if err != nil {
		return nil, fmt.Errorf("%w; go to a project, or name a server with -server", err)
	}
	project.Waiting = func() {
		fmt.Fprintf(stderr, "trawl: building an index of %s, for this and later searches\n", visible(project.Top()))
	}
	answer, err := project.Search(ctx, opts.query)
	if err != nil {
		return nil, err
	}
	name := nameFrom(here, project.Top())
	if opts.json {
		err = json.NewEncoder(stdout).Encode(answer)
	} else {
		err = printAnswer(stdout, answer.Files, color, func(f api.File) string { return name(f.Path) })
	}
	if err != nil {
		return nil, fmt.Errorf("writing output: %w", err)
	}
	if note := changedNote(answer, name); note != "" {
		fmt.Fprintf(stderr, "trawl: %s\n", visible(note))
	}
	return answer.SearchResponse, nil
}

// nameFrom returns a function that turns paths in the project at top into paths
// that work in the directory here.
func nameFrom(here, top string) func(string) string {
	// Git gives the top directory without symbolic links.
	if real, err := filepath.EvalSymlinks(here); err == nil {
		here = real
	}
	prefix, err := filepath.Rel(here, top)
	if err != nil {
		prefix = top
	}
	return func(path string) string { return filepath.Join(prefix, path) }
}

// changedNote says which files have changed since the commit that was searched. It
// returns "" if none has.
func changedNote(answer *local.Answer, name func(string) string) string {
	const most = 3 // names
	n := len(answer.Changed)
	var note string
	if n > 0 {
		var names []string
		for _, path := range answer.Changed[:min(n, most)] {
			names = append(names, name(path))
		}
		list := strings.Join(names, ", ")
		if n > most {
			list += fmt.Sprintf(" and %d more", n-most)
		}
		note = fmt.Sprintf("%s changed since the last commit, which is what was searched: %s", count(n, "file"), list)
	}
	if answer.NewFilesUnknown {
		note = strings.TrimPrefix(note+"; new files were not looked for, as that takes long here", "; ")
	}
	return note
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// manage runs one of the options that take no pattern.
func manage(ctx context.Context, opts *options, stdout io.Writer) error {
	switch {
	case opts.version:
		_, err := fmt.Fprintln(stdout, "trawl", versionName())
		return err
	case opts.mcp:
		return serveAgent(ctx)
	case opts.setup:
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		self, err := lastingPath()
		if err != nil {
			return err
		}
		return connectAgents(ctx, home, self, os.Stdin, stdout)
	}
	cfg, err := projectConfig()
	switch {
	case err != nil:
		return err
	case opts.stop:
		return local.Stop(ctx, cfg)
	case opts.clear:
		return local.Clear(ctx, cfg)
	}
	all, err := local.List(ctx, cfg)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		_, err = fmt.Fprintf(stdout, "There are no indexes in %s.\n", visible(cfg.Cache))
		return err
	}
	slices.SortFunc(all, func(a, b local.Status) int { return cmp.Compare(a.Top, b.Top) })
	for _, s := range all {
		state := "stopped"
		if s.PID != 0 {
			state = "running"
		}
		if _, err := fmt.Fprintf(stdout, "%s  %8.1f MB  %s\n", state, float64(s.Bytes)/1e6, visible(s.Top)); err != nil {
			return err
		}
	}
	return nil
}
