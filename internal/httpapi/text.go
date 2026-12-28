package httpapi

import (
	"unicode/utf8"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// toValid replaces every byte that is not part of valid UTF-8 by U+FFFD.
func toValid(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return string([]rune(string(b)))
}

// toText is toValid for a line with matches. It moves the ranges along with the
// text and keeps the promises that api.Range makes: in order, not overlapping,
// and no character split. A pattern with \C can match part of a character; that
// match is widened to the whole of it.
func toText(b []byte, ranges []*trawlv1.Range) (string, []api.Range) {
	text := toValid(b)
	moved := len(text) != len(b)
	out := make([]api.Range, 0, len(ranges))
	last := 0
	for _, r := range ranges {
		begin, end := min(int(r.Begin), len(b)), min(int(r.End), len(b))
		if begin > end {
			continue
		}
		if moved {
			begin, end = moveOffset(b, begin), moveOffset(b, end)
		}
		for begin > 0 && begin < len(text) && !utf8.RuneStart(text[begin]) {
			begin--
		}
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end++
		}
		begin = max(begin, last)
		if begin > end {
			continue
		}
		out = append(out, api.Range{Begin: begin, End: end})
		last = end
	}
	return text, out
}

// moveOffset returns where byte i of b ends up in toValid(b).
func moveOffset(b []byte, i int) int {
	moved := 0
	for pos := 0; pos < i; {
		r, size := utf8.DecodeRune(b[pos:])
		if pos+size > i {
			return moved + i - pos // inside a character, which is always a valid one
		}
		pos += size
		moved += utf8.RuneLen(r)
	}
	return moved
}
