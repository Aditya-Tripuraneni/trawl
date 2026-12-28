package harness

import (
	"regexp"
	"strings"
)

// MatchingLines counts the lines of a file that match, the slow and obvious
// way: for tests to compare Trawl's answers with.
func MatchingLines(re *regexp.Regexp, content string) uint64 {
	matching := uint64(0)
	for line := range strings.Lines(content) {
		if re.MatchString(strings.TrimSuffix(line, "\n")) {
			matching++
		}
	}
	return matching
}
