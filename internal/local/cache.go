package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Status describes the index of one project.
type Status struct {
	Top   string // the project's top directory
	PID   int    // of its server, or 0 if none runs
	Bytes int64  // that the index takes up on disk

	dir      string
	programs string
}

// List returns what the cache contains, in no particular order.
func List(ctx context.Context, cfg Config) ([]Status, error) {
	entries, err := os.ReadDir(cfg.Cache)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var all []Status
	for _, entry := range entries {
		dir := filepath.Join(cfg.Cache, entry.Name())
		text, err := os.ReadFile(filepath.Join(dir, projectFile))
		var o owner
		if err != nil || json.Unmarshal(text, &o) != nil || o.dir(cfg.Cache) != dir {
			continue // not ours
		}
		s := Status{Top: o.Top, dir: dir, programs: o.Programs}
		if s.PID, err = serverPID(ctx, dir); err != nil {
			return nil, fmt.Errorf("asking the server of %s: %w", s.Top, err)
		}
		s.Bytes = size(dir)
		all = append(all, s)
	}
	return all, nil
}

// size adds up the files below dir. What disappears meanwhile does not count.
func size(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func serverPID(ctx context.Context, dir string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := call(ctx, newHTTPClient(dir), http.MethodGet, pathState)
	if notRunning(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var s state
	err = json.NewDecoder(resp.Body).Decode(&s)
	return s.PID, err
}

// Stop stops the servers of all projects. The next search starts one again.
func Stop(ctx context.Context, cfg Config) error {
	all, err := List(ctx, cfg)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range all {
		errs = append(errs, stopServer(ctx, s.dir))
	}
	return errors.Join(errs...)
}

// stopServer returns once the server is gone, if there was one.
func stopServer(ctx context.Context, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := call(ctx, newHTTPClient(dir), http.MethodPost, pathStop)
	if err == nil {
		resp.Body.Close()
	}
	for {
		lock, err := tryLock(dir)
		if lock != nil {
			lock.Close()
		}
		if lock != nil || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the server in %s does not stop: %w", dir, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Clear stops all servers and deletes all indexes.
func Clear(ctx context.Context, cfg Config) error {
	if err := Stop(ctx, cfg); err != nil {
		return err
	}
	all, err := List(ctx, cfg)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range all {
		deleted, err := remove(s.dir)
		if err == nil && !deleted {
			err = fmt.Errorf("%s is being searched again", s.Top)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// remove deletes the directory of a project, unless its server runs.
func remove(dir string) (bool, error) {
	lock, err := tryLock(dir)
	if lock == nil {
		return false, err
	}
	defer lock.Close() // after the directory is gone; see tryLock
	return true, os.RemoveAll(dir)
}

// deleteUnused deletes the indexes that nobody has needed for a long time.
func deleteUnused(cfg Config, programs string, log *slog.Logger) {
	all, err := List(context.Background(), cfg)
	if err != nil {
		log.Warn("looking for unused indexes", "error", err)
	}
	for _, s := range all {
		limit := unusedFor
		if s.programs != programs {
			limit = unusedByOthersFor
		}
		info, err := os.Stat(filepath.Join(s.dir, lockFile))
		if err != nil || time.Since(info.ModTime()) < limit {
			continue
		}
		if deleted, err := remove(s.dir); err != nil {
			log.Warn("deleting an unused index", "project", s.Top, "error", err)
		} else if deleted {
			log.Info("deleted an unused index", "project", s.Top)
		}
	}
}

// makePrivate makes the directory of a project, in which only the user can read or
// change anything.
func makePrivate(cache, dir string) error {
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return err
	}
	// Whoever can write here could put another directory in the place of ours.
	info, err := os.Stat(cache)
	if err != nil {
		return err
	}
	if !isMine(info) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("others may be able to change what is in %s; set TRAWL_CACHE to a directory that only you can write to", cache)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if info, err = os.Lstat(dir); err != nil {
		return err
	}
	if !isMine(info) || !info.IsDir() {
		return fmt.Errorf("%s is not a directory of yours", dir)
	}
	return os.Chmod(dir, 0o700)
}

func isMine(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

// tryLock makes the caller the only one to use the directory of a project, until
// it closes the file or ends. It returns nil if there is another.
func tryLock(dir string) (*os.File, error) {
	name := filepath.Join(dir, lockFile)
	for {
		file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			file.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				err = nil
			}
			return nil, err
		}
		// The directory may have been deleted between the two calls, and made
		// again by someone who will lock another file of this name.
		mine, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, err
		}
		if there, err := os.Stat(name); err == nil && os.SameFile(mine, there) {
			return file, nil
		}
		file.Close()
	}
}
