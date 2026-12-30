package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// grep's default colours.
const (
	colorPath  = "\x1b[35m"
	colorLine  = "\x1b[32m"
	colorPunct = "\x1b[36m"
	colorMatch = "\x1b[1;31m"
	colorReset = "\x1b[m"
)

// printer writes to a bufio.Writer, which remembers the first error until it is
// flushed.
type printer struct {
	w     *bufio.Writer
	color bool
}

func (p printer) print(color, s string) {
	if p.color && color != "" && s != "" {
		p.w.WriteString(color)
		p.w.WriteString(s)
		p.w.WriteString(colorReset)
		return
	}
	p.w.WriteString(s)
}

// printAnswer writes one "name:number:text" line per matching line.
func printAnswer(out io.Writer, files []api.File, color bool, nameOf func(api.File) string) error {
	p := printer{bufio.NewWriter(out), color}
	for _, f := range files {
		name := visible(nameOf(f))
		for _, l := range f.Lines {
			p.print(colorPath, name)
			p.print(colorPunct, ":")
			p.print(colorLine, fmt.Sprint(l.Number))
			p.print(colorPunct, ":")
			p.printText(l)
			p.w.WriteByte('\n')
		}
	}
	return p.w.Flush()
}

func (p printer) printText(l api.Line) {
	text := strings.TrimSuffix(l.Text, "\r") // from a file with Windows line endings
	end := 0
	for _, r := range l.Ranges {
		begin := min(max(r.Begin, end), len(text))
		p.print("", visible(text[end:begin]))
		end = min(max(r.End, begin), len(text))
		p.print(colorMatch, visible(text[begin:end]))
	}
	p.print("", visible(text[end:]))
	if l.Truncated {
		p.print("", "...")
		if len(l.Ranges) == 0 {
			p.print("", " [match is further right]")
		}
	}
}

// visible spells out the characters that a terminal would obey instead of
// showing: control characters, which can move the cursor, set the clipboard or
// worse, and those that reverse the direction of text. Searched files must not
// be able to do that to whoever searches them.
func visible(s string) string {
	if !strings.ContainsFunc(s, obeyed) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case !obeyed(r):
			b.WriteRune(r)
		case r < 0x80:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

func obeyed(r rune) bool {
	return r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r))
}
