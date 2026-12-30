package local

import (
	"regexp/syntax"
	"slices"
	"strings"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// needsLineBreak reports whether only text with a line break can match. Such a
// search never finds anything, and that would look like an answer.
func needsLineBreak(q api.Query) bool {
	if q.Literal {
		return strings.Contains(q.Pattern, "\n")
	}
	re, err := syntax.Parse(q.Pattern, syntax.Perl)
	return err == nil && requiresLineBreak(re) // else RE2 explains what is wrong
}

func requiresLineBreak(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, '\n')
	case syntax.OpCharClass:
		return slices.Equal(re.Rune, []rune{'\n', '\n'}) // the only range
	case syntax.OpCapture, syntax.OpPlus:
		return requiresLineBreak(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min > 0 && requiresLineBreak(re.Sub[0])
	case syntax.OpConcat:
		return slices.ContainsFunc(re.Sub, requiresLineBreak)
	case syntax.OpAlternate:
		return !slices.ContainsFunc(re.Sub, func(sub *syntax.Regexp) bool { return !requiresLineBreak(sub) })
	}
	return false
}
