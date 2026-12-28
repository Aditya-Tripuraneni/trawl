package ingest

import "testing"

// The assignment is part of the index format: changing it would send files to
// other shards under the same generation id. The expected values were computed
// with a separate implementation of FNV-1a.
func TestShardOfIsStable(t *testing.T) {
	counts := [4]int{1, 4, 7, 16}
	for _, test := range []struct {
		repo, path string
		want       [4]int // for each of counts
	}{
		{"linux", "kernel/sched/core.c", [4]int{0, 3, 6, 15}},
		{"linux", "README", [4]int{0, 1, 4, 5}},
		{"go", "src/fmt/print.go", [4]int{0, 3, 0, 7}},
		{"a", "b/c", [4]int{0, 0, 1, 12}},
		{"a/b", "c", [4]int{0, 0, 6, 0}},
		{"r", "\xff\xfe", [4]int{0, 2, 1, 10}},
		{"r", "", [4]int{0, 3, 3, 15}},
	} {
		for i, count := range counts {
			if got := shardOf(test.repo, []byte(test.path), count); got != test.want[i] {
				t.Errorf("shardOf(%q, %q, %d) = %d, want %d", test.repo, test.path, count, got, test.want[i])
			}
		}
	}
}
