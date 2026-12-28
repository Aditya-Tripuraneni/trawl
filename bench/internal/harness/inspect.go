package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
)

// SegmentStats is what trawl-index --inspect says about segment files.
type SegmentStats struct {
	Files        int64 `json:"files"`
	Postings     int64 `json:"postings"`      // (trigram, chunk) pairs
	PostingBytes int64 `json:"posting_bytes"` // what their lists take
	IndexBytes   int64 `json:"index_bytes"`   // all but the contents of the files
	ContentBytes int64 `json:"content_bytes"`
	FileBytes    int64 `json:"file_bytes"` // of the segment as a whole
}

// InspectIndex adds up the segments of an index and counts them.
func InspectIndex(ctx context.Context, binDir, index string) (sum SegmentStats, segments int, err error) {
	files, err := filepath.Glob(filepath.Join(index, "*.seg"))
	if err != nil {
		return sum, 0, err
	}
	for _, file := range files {
		out, err := exec.CommandContext(ctx, filepath.Join(binDir, "trawl-index"), "--inspect", file).Output()
		if err != nil {
			return sum, 0, fmt.Errorf("inspect %s: %w", file, err)
		}
		var s SegmentStats
		if err := json.Unmarshal(out, &s); err != nil {
			return sum, 0, fmt.Errorf("inspect %s: %w", file, err)
		}
		sum.Files += s.Files
		sum.Postings += s.Postings
		sum.PostingBytes += s.PostingBytes
		sum.IndexBytes += s.IndexBytes
		sum.ContentBytes += s.ContentBytes
		sum.FileBytes += s.FileBytes
	}
	return sum, len(files), nil
}
