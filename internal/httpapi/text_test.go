package httpapi

import (
	"math/rand/v2"
	"slices"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func TestToText(t *testing.T) {
	const bad = "\uFFFD"
	for _, tc := range []struct {
		name   string
		in     string
		ranges []uint32
		text   string
		marked []string // what each range covers in text
	}{
		{"plain", "int main()", []uint32{4, 8}, "int main()", []string{"main"}},
		{"no matches", "abc", nil, "abc", nil},
		{"empty line", "", []uint32{0, 0}, "", []string{""}},
		{"multi-byte", "naïve café", []uint32{7, 12}, "naïve café", []string{"café"}},
		{"invalid byte before", "\xffabc", []uint32{1, 3}, bad + "abc", []string{"ab"}},
		{"invalid byte inside", "a\xffb c", []uint32{0, 3}, "a" + bad + "b c", []string{"a" + bad + "b"}},
		{"invalid byte is the match", "a\xfe\xffb", []uint32{1, 2, 2, 3}, "a" + bad + bad + "b", []string{bad, bad}},
		{"real replacement character", bad + "ab", []uint32{3, 4}, bad + "ab", []string{"a"}},
		{"character cut off at the end", "ab\xe2\x82", []uint32{1, 2}, "ab" + bad + bad, []string{"b"}},
		{"splits a character", "a€b", []uint32{2, 3}, "a€b", []string{"€"}},
		{"splits one after an invalid byte", "\xffa€b", []uint32{3, 4}, bad + "a€b", []string{"€"}},
		{"two ranges in one character", "a€b", []uint32{1, 2, 2, 5}, "a€b", []string{"€", "b"}},
		{"beyond the end", "abc", []uint32{1, 99}, "abc", []string{"bc"}},
		{"backwards", "abc", []uint32{2, 1}, "abc", nil},
		{"a begin without an end", "abc", []uint32{0, 1, 2}, "abc", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, ranges := toText([]byte(tc.in), tc.ranges)
			if text != tc.text {
				t.Errorf("text: got %q, want %q", text, tc.text)
			}
			var marked []string
			for _, r := range ranges {
				marked = append(marked, text[r.Begin:r.End])
			}
			if !slices.Equal(marked, tc.marked) {
				t.Errorf("marked: got %q, want %q", marked, tc.marked)
			}
		})
	}
}

// Whatever a shard sends, the ranges must be usable without further checks.
// During an update, shards of the last version still send a message with a begin
// and an end for each match, as field 3. No highlight is better than a wrong one.
func TestMatchesFromOlderShards(t *testing.T) {
	old := protowire.AppendTag(nil, 2, protowire.BytesType)
	old = protowire.AppendString(old, "0123456789012345678901234")
	old = protowire.AppendTag(old, 3, protowire.BytesType)
	old = protowire.AppendBytes(old, []byte{1 << 3, 20, 2 << 3, 25}) // begin: 20, end: 25
	var line trawlv1.LineMatch
	if err := proto.Unmarshal(old, &line); err != nil {
		t.Fatal(err)
	}
	if text, ranges := toText(line.Text, line.MatchOffsets); len(text) != 25 || len(ranges) != 0 {
		t.Errorf("got %q with ranges %v, want the text without any", text, ranges)
	}
}

func TestToTextAlwaysGivesUsableRanges(t *testing.T) {
	alphabet := []string{"a", " ", "é", "€", "𝄞", "\uFFFD", "\xff", "\xe2", "\x82", "\xf0\x9d"}
	for range 20_000 {
		var in string
		for range rand.IntN(8) {
			in += alphabet[rand.IntN(len(alphabet))]
		}
		var offsets []uint32
		for range rand.IntN(8) {
			offsets = append(offsets, rand.Uint32N(uint32(len(in)+3)))
		}
		if rand.IntN(4) > 0 {
			slices.Sort(offsets) // as a shard should send them
		}
		text, ranges := toText([]byte(in), offsets)
		if !utf8.ValidString(text) {
			t.Fatalf("%q became %q, which is not valid UTF-8", in, text)
		}
		if utf8.RuneCountInString(text) != utf8.RuneCountInString(in) {
			t.Fatalf("%q became %q, with a different number of characters", in, text)
		}
		end := 0
		for _, r := range ranges {
			if r.Begin < end || r.End < r.Begin || r.End > len(text) || !onBoundary(text, r) {
				t.Fatalf("%q with %v gave bad ranges %v", in, offsets, ranges)
			}
			end = r.End
		}
	}
}

func onBoundary(s string, r api.Range) bool {
	return utf8.ValidString(s[:r.Begin]) && utf8.ValidString(s[r.Begin:r.End])
}
