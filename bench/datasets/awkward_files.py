#!/usr/bin/env python3
"""Writes documents that are awkward to search, for trawl-index to read.

Chosen to sit on the edges of what the engine does: how it splits lines and
chunks, its 16 and 32 byte vector loops, its trigrams, case folding outside
ASCII, bytes that are not UTF-8, and lines so long that it has to search them in
pieces.

usage: python3 -I awkward_files.py > awkward.docs
"""

import pathlib
import random
import re
import sys

sys.dont_write_bytecode = True  # keeps __pycache__ out of the repository
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import docstream  # noqa: E402

SEGMENT_H = pathlib.Path(__file__).resolve().parents[2] / "engine" / "src" / "core" / "segment.h"
# Read from the engine, or these files would miss the edges once it changes.
CHUNK = int(re.search(r"kChunkBytes = (\d+) << 10;", SEGMENT_H.read_text())[1]) << 10
KELVIN = "\u212a"  # folds to k
LONG_S = "\u017f"  # folds to s


def files():
    yield "empty", b""
    yield "one-newline", b"\n"
    yield "only-newlines", b"\n" * 300
    yield "no-final-newline", b"first\nlast"
    yield "blank-last-line", b"first\n\n"
    yield "one-byte", b"a"
    yield "two-bytes", b"ab"
    yield "crlf", b"int main(void)\r\n{\r\n\treturn 0;\r\n}\r\n\r\n"
    yield "cr-only", b"one\rtwo\rthree"
    yield "nul", b"a\0b\n\0\0\0\nfoo\0bar\n\0"
    yield "every-byte", bytes(range(256))
    yield "every-byte-by-line", b"".join(b"x%cy\n" % i for i in range(256) if i != 10)
    yield "whitespace", b" \n\t\n \t \n\v\n\f\n  x  \n\xc2\xa0\n\xe2\x80\xa8\n\xc2\x85\n"

    # Not UTF-8: stray continuation bytes, cut-off, overlong and surrogate
    # sequences, values that are too large, each also at the end of a line.
    broken = [b"\x80", b"\xbf\xbf", b"\xc3", b"\xe2\x82", b"\xf0\x9f\x98", b"\xc0\xaf", b"\xe0\x80\xaf",
              b"\xed\xa0\x80", b"\xf4\x90\x80\x80", b"\xff\xfe", b"\xfe\xfe\xff\xff"]
    yield "broken-utf8", b"".join(b"foo" + s + b"bar\nabc" + s + b"\n" + s + b"\n" for s in broken)
    yield "broken-utf8-at-end", b"abc\xe2\x84"
    yield "latin1", "caf\xe9 stra\xdfe na\xefve\n".encode("latin-1") * 3
    yield "utf16", "int main\n".encode("utf-16-le")

    folds = [f"{KELVIN}malloc", f"{KELVIN}MALLOC", f"ma{LONG_S}k", f"MA{LONG_S}{KELVIN}", f"{LONG_S}{LONG_S}{LONG_S}",
             f"{KELVIN}", f"cla{LONG_S}{LONG_S} Foo", f"ta{LONG_S}{KELVIN}_{LONG_S}truct", f"x{KELVIN}", f"{LONG_S}x"]
    for i, text in enumerate(folds):  # apart, so that only some files are exotic
        yield f"folds-{i}", text.encode() + b"\n"
    yield "folds-together", "\n".join(folds).encode()
    yield "other-folds", ("\u0130\u0131iI \u03c3\u03c2\u03a3 \u1e9e\xdf \u01c5\u01c4\u01c6 \u0345\u03b9\u0399\u1fbe "
                          "\xb5\u03bc\u039c \xe5\u212b\xc5 \u03c9\u2126\u03a9\n").encode()

    yield "scripts", ("".join(chr(c) for c in range(0xA1, 0x250)) + "\n"
                      "\u0391\u03b8\u03ae\u03bd\u03b1 \u041c\u043e\u0441\u043a\u0432\u0430 \u05e9\u05dc\u05d5\u05dd "
                      "\u0645\u0631\u062d\u0628\u0627 \u0928\u092e\u0938\u094d\u0924\u0947 \u4f60\u597d\u4e16\u754c "
                      "\u3053\u3093\u306b\u3061\u306f \uc548\ub155 \u0e2a\u0e27\u0e31\u0e2a\u0e14\u0e35\n").encode()
    yield "four-byte", ("\U0001f600\U0001f680 x\U0001f468\u200d\U0001f469\u200d\U0001f467y\n"
                        "\U00010400\U00010428 \U0001d4d0 \U0010ffff\n\ufffd\ufeff\n").encode()
    yield "combining", "e\u0301 \xe9 a\u030a \xe5\n".encode()

    yield "word-edges", (b"foo\n_foo\nfoo_\n foo \n-foo-\nfoo1\n1foo\nfoo.bar\nfoo-bar\nfoo_bar\nfoobar\n\xc3\xa9foo\xc3\xa9\n"
                         b"-\n--\n_\n$\n^\n.\n\\\n\\b\n[a]\n(a)\n{2}\na{2}\naa\na{02}\na{,2}\n|\n*\n+\n?\n/\n")
    yield "samples", (b"2026-12-27T21:06:00Z 127.0.0.1 ::1 0xDEADBEEF 0755 1e-9 3.14 -42 100%\n"
                      b"user@example.com https://example.com/a/b?c=d&e=f#g <a href=\"x\">y</a> &amp;\n"
                      b"{\"key\": [1, 2, null, true]} key=value; path=/; $HOME ${HOME} $(pwd) `ls`\n"
                      b"C:\\Windows\\System32 ../../etc/passwd file.tar.gz v1.2.3-rc.1+build\n"
                      b"/* comment */ // comment\n# comment\n-- comment\n<!-- comment -->\n"
                      b"The quick brown fox jumps over the lazy dog. THE QUICK BROWN FOX.\n"
                      b"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"
                      b"abcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabcabc\n")

    # Every distance from the start and the end of the text, for the vector loops.
    yield "offsets", b"".join(b"." * n + b"needle" + b"." * (n % 7) + b"\n" for n in range(70))
    for n in (15, 16, 17, 31, 32, 33):
        yield f"needle-ends-at-{n}", (b"." * (n - 6)) + b"needle"
    yield "nearly", b"needl needles needIe eedle nneedle NEEDLE Needle\n"

    # Lines that end just before, on and just after where a chunk is cut.
    for n in (-2, -1, 0, 1):
        yield f"chunk{n:+d}", b"start\n" + b"x" * (CHUNK - 7 + n) + b"\nafter needle\nend"
    yield "chunk-blank-lines", b"y" * (CHUNK - 2) + b"\n\n\n\nneedle\n"
    yield "line-over-chunk", b"head\n" + b"z" * 20000 + b" needle " + b"z" * 20000 + b" needle\ntail needle\n"
    yield "line-over-chunk-alone", b"q" * (CHUNK + 1)
    yield "long-line", b"ab " * 2000 + b"needle" + "\u00e9".encode() * 300
    # As in minified code. Without a line of this size, no pattern of ordinary
    # complexity needs more than one piece.
    words = random.Random(1).choices(["var", "a", "b1", "function", "return", "null", "0", "1e3", "'x'", "\"y z\"", "=",
                                      "==", "(", ")", "{", "}", ";", ",", "+", "caf\u00e9", "\u4e2d\u6587"], k=90000)
    yield "very-long-line", b"short\n" + "".join(words).encode() + b" needle" + "ma\u017f\u212a\nshort\n".encode()


def main():
    for name, content in files():
        docstream.write(sys.stdout.buffer, "awkward", name.encode(), content)


if __name__ == "__main__":
    main()
