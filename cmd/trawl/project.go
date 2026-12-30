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
	self, err := os.Executable()
	if err != nil {
		return local.Config{}, err
	}
	return configFor(self)
}

// configFor returns the configuration for the installation that self belongs to.
func configFor(self string) (local.Config, error) {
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
	cfg.Serve = []string{self, serveProject}
	if cfg.Index, err = programs.FindNextTo(self, "trawl-index"); err != nil {
		return cfg, err
	}
	cfg.Shard, err = programs.FindNextTo(self, "trawl-shard")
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
		if errors.Is(err, local.ErrNoProject) {
			err = fmt.Errorf("%w; go to a project, or name a server with -server", err)
		}
		return nil, err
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
	for _, note := range changeNotes(answer, name) {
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
	return func(path string) string {
		full := filepath.Join(top, path)
		if name, err := filepath.Rel(here, full); err == nil {
			return name
		}
		return full
	}
}

// changeNotes says which files differ from the commit that was searched.
func changeNotes(answer *local.Answer, name func(string) string) []string {
	list := func(paths []string) string {
		const most = 3
		var names []string
		for _, path := range paths[:min(len(paths), most)] {
			names = append(names, name(path))
		}
		text := strings.Join(names, ", ")
		if len(paths) > most {
			text += fmt.Sprintf(" and %d more", len(paths)-most)
		}
		return text
	}
	var notes []string
	switch n := len(answer.Changed); {
	case n == 1:
		notes = append(notes, "1 file changed since the last commit, and was searched as it was then: "+list(answer.Changed))
	case n > 1:
		notes = append(notes, fmt.Sprintf("%d files changed since the last commit, and were searched as they were then: %s", n, list(answer.Changed)))
	}
	switch n := len(answer.New); {
	case n == 1:
		notes = append(notes, "1 new file was not searched, because it is not committed: "+list(answer.New))
	case n > 1:
		notes = append(notes, fmt.Sprintf("%d new files were not searched, because they are not committed: %s", n, list(answer.New)))
	}
	if answer.NewFilesUnknown {
		notes = append(notes, "files that git does not track were not looked for, as that takes long here")
	}
	return notes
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
		if err = local.Stop(ctx, cfg); err == nil {
			_, err = fmt.Fprintln(stdout, "No server is running any more.")
		}
		return err
	case opts.clear:
		if err = local.Clear(ctx, cfg); err == nil {
			_, err = fmt.Fprintln(stdout, "No server is running any more, and all indexes are deleted.")
		}
		return err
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
