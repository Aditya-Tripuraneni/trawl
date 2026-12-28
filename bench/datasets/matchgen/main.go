// Command matchgen makes texts from regular expressions. A pattern that matches
// nothing proves little about a search engine, and most patterns taken from
// real programs match nothing in any given corpus.
//
// It reads one JSON string per line, a pattern, and writes one JSON array per
// line: the pattern followed by
//
//	a text it matches
//	another one, inside a longer line
//	a third with its letters swapped for others that are equal when ignoring
//	case, including U+212A for "k" and U+017F for "s"
//	a near miss: the first with one character changed
//	the pattern itself, for searches that take it literally
//
// Assertions such as \b are not solved for, so a "match" is only likely to be
// one; trawl-validate finds out and counts them. For patterns that Go's parser
// refuses only the last text is written. The output depends only on the input
// and the seed.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp/syntax"
	"strings"
	"unicode"
)

const maxText = 2000 // bytes; longer texts are left out

func main() {
	seed := flag.Uint64("seed", 1, "random `seed`")
	flag.Parse()
	if err := run(*seed); err != nil {
		fmt.Fprintln(os.Stderr, "matchgen:", err)
		os.Exit(1)
	}
}

func run(seed uint64) error {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 64<<20)
	out := bufio.NewWriter(os.Stdout)
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	for n := uint64(0); in.Scan(); n++ {
		var pattern string
		if err := json.Unmarshal(in.Bytes(), &pattern); err != nil {
			return fmt.Errorf("line %d: %w", n+1, err)
		}
		// Seeding by line keeps each line's output independent of the others.
		g := generator{rand.New(rand.NewPCG(seed, n))}
		if err := encoder.Encode(append([]string{pattern}, g.texts(pattern)...)); err != nil {
			return err
		}
	}
	if err := in.Err(); err != nil {
		return err
	}
	return out.Flush()
}

type generator struct{ *rand.Rand }

func (g generator) texts(pattern string) []string {
	var out []string
	add := func(s string) {
		if len(s) <= maxText {
			out = append(out, s)
		}
	}
	if re, err := syntax.Parse(pattern, syntax.Perl); err == nil {
		var texts [3]string
		for i := range texts {
			var b strings.Builder
			g.write(&b, re)
			texts[i] = b.String()
		}
		add(texts[0])
		add(g.surround(texts[1]))
		add(strings.Map(g.fold, texts[2]))
		add(g.damage(texts[0]))
	}
	add(pattern)
	return out
}

// write appends a string that re matches, assertions aside.
func (g generator) write(b *strings.Builder, re *syntax.Regexp) {
	if b.Len() > maxText {
		return
	}
	switch re.Op {
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 {
				r = g.fold(r)
			}
			b.WriteRune(r)
		}
	case syntax.OpCharClass:
		b.WriteRune(g.pick(re.Rune))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteRune(g.pick([]rune{' ', '~', ' ', '~', 'a', 'z', 0x80, unicode.MaxRune}))
	case syntax.OpCapture, syntax.OpConcat:
		for _, sub := range re.Sub {
			g.write(b, sub)
		}
	case syntax.OpAlternate:
		g.write(b, re.Sub[g.IntN(len(re.Sub))])
	case syntax.OpStar:
		g.repeat(b, re.Sub[0], 0, -1)
	case syntax.OpPlus:
		g.repeat(b, re.Sub[0], 1, -1)
	case syntax.OpQuest:
		g.repeat(b, re.Sub[0], 0, 1)
	case syntax.OpRepeat:
		g.repeat(b, re.Sub[0], re.Min, re.Max)
	}
}

func (g generator) repeat(b *strings.Builder, re *syntax.Regexp, min, max int) {
	n := min + g.IntN(3)
	if max >= 0 && n > max {
		n = max
	}
	for range n {
		g.write(b, re)
	}
}

// pick chooses from a class given as pairs of bounds. Every range is equally
// likely, however wide, and newlines are avoided because no line has one.
func (g generator) pick(ranges []rune) rune {
	if len(ranges) == 0 {
		return 'x'
	}
	for range 8 {
		i := 2 * g.IntN(len(ranges)/2)
		lo, hi := ranges[i], ranges[i+1]
		// Mostly stay with characters that appear in source code.
		if lo < unicode.MaxASCII && hi > unicode.MaxASCII && g.IntN(8) != 0 {
			hi = unicode.MaxASCII
		}
		if r := lo + rune(g.IntN(int(hi-lo)+1)); r != '\n' {
			return r
		}
	}
	return 'x'
}

// fold returns r or a character equal to it when ignoring case.
func (g generator) fold(r rune) rune {
	for range g.IntN(4) {
		r = unicode.SimpleFold(r)
	}
	return r
}

// surround puts a text in the middle of a line, or a line among others.
func (g generator) surround(s string) string {
	switch g.IntN(4) {
	case 0:
		return "x" + s + "y"
	case 1:
		return "one\n\n" + s + "\ntwo\n"
	case 2:
		return s + "\r\n"
	default:
		return "if (" + s + ") return;\n"
	}
}

// damage changes one character.
func (g generator) damage(s string) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return "x"
	}
	i := g.IntN(len(runes))
	switch g.IntN(3) {
	case 0:
		return string(runes[:i]) + string(runes[i+1:])
	case 1:
		return string(runes[:i]) + "~" + string(runes[i:])
	default:
		runes[i]++
		return string(runes)
	}
}
