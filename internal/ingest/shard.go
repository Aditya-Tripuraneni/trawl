package ingest

import (
	"fmt"
	"hash/fnv"
	"io"
)

// shardOf assigns a file to a shard. It depends only on names, so a file stays
// in its shard when its content changes.
func shardOf(repo string, path []byte, shards int) int {
	h := fnv.New64a()
	io.WriteString(h, repo)
	h.Write([]byte{0})
	h.Write(path)
	return int(h.Sum64() % uint64(shards))
}

func shardFile(shard int) string { return fmt.Sprintf("shard-%03d.seg", shard) }
