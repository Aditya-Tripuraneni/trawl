// Package local searches the git project that the user is in, with nothing to set
// up. The first search builds an index in the user's cache directory and starts a
// server for the project in the background. That server follows new commits, and
// stops when nobody has searched for a while.
package local

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Config says where indexes are kept and which programs do the work.
type Config struct {
	Cache string        // directory for the indexes of all projects
	Serve []string      // command that calls Serve for the project named by one more argument
	Index string        // the trawl-index program
	Shard string        // the trawl-shard program
	Idle  time.Duration // how long a server waits for another search before it stops
}

// What the directory of a project contains.
const (
	projectFile = "project" // an owner in JSON, which also marks the directory as ours
	lockFile    = "lock"    // held by the server; its age says when one was last started
	socketFile  = "socket"  // where the server listens
	logFile     = "log"
	indexDir    = "index"  // as package ingest lays it out
	shardsDir   = "shards" // the sockets of the shard servers
)

// Indexes that nobody has needed for this long are deleted: sooner if they belong to
// other programs than the ones that look, which are most likely an old version.
const (
	unusedFor         = 30 * 24 * time.Hour
	unusedByOthersFor = 24 * time.Hour
)

// owner is whom a directory in the cache belongs to. Different versions of the
// programs share nothing, so that they can be used at the same time.
type owner struct {
	Top      string `json:"top"`      // the project's top directory
	Programs string `json:"programs"` // see Config.programs
}

func (o owner) dir(cache string) string {
	sum := sha256.Sum256([]byte(o.Programs + "\x00" + o.Top))
	return filepath.Join(cache, hex.EncodeToString(sum[:8]))
}

// programs identifies the installed programs.
func (cfg Config) programs() (string, error) {
	h := sha256.New()
	for _, program := range []string{cfg.Serve[0], cfg.Index, cfg.Shard} {
		info, err := os.Stat(program)
		if err != nil {
			return "", err
		}
		fmt.Fprintln(h, info.Size(), info.ModTime().UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}
