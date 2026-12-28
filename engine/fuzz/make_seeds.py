#!/usr/bin/env python3
"""Writes a small seed corpus for each fuzzer.

usage: python3 make_seeds.py DIRECTORY
"""

import pathlib
import sys

# (pattern, text): one for each kind of thing the planner or matcher handles.
SEARCHES = [
    (rb"foo", b"foo\nxfoo\x1efo o"),
    (rb"abc|bcd|cde", b"xabcd\n\ncde"),
    (rb"(foo|foobar|ba)z", b"foobaz\nbaz\x1efooz"),
    (rb"\bfoo\b", b"foo\n_foo\nfoo-bar"),
    (rb"^foo$", b"foo\nfoo \n\x1efoo"),
    (rb"-(\b$)", b"-\na-"),
    (rb"(?i)mask[a-c]+x?", "ma\u017f\u212aab\nMASKC".encode()),
    (rb"[sS]y|[kK]x", "\u017fy\nSy\u212ax\nkx".encode()),
    (rb"(?i:foo)BAR|[^x]{2,3}y", b"FOOBAR\nabcy"),
    (rb"a(bc|de){2,}f*?g", b"abcdeg\nabcg"),
    (rb"\Qa.b\E{2}\.", b"a.bb.\na.b"),
    (rb"\Aab\C\z", b"abc\nabcd\nab\xff"),
    (rb"(?-m)^\s*$", b"\n \n\t\n"),
    (rb"[[:alpha:]\d-]+\pL\x{e9}", "ab1-x\u00e9\n".encode()),
    (rb"x{02}|[[:]a|\n", b"x{02}\n[a"),
    ("caf\u00e9|na\u00efve".encode(), "caf\u00e9\nna\u00efve\ncafe".encode()),
]


def search_seed(pattern, text, flags):
    """In the order search_fuzzer.cc reads it. FuzzedDataProvider takes integers
    from the end and strings from the front, where "\\" and any other byte but
    "\\" end a string and "\\\\" stands for one "\\"."""
    escaped = pattern.replace(b"\\", b"\\\\")
    return escaped + b"\\x" + text + bytes([1, flags])


def main():
    root = pathlib.Path(sys.argv[1])
    for name in ("search", "segment", "postings", "finder", "planner"):
        (root / name).mkdir(parents=True, exist_ok=True)
    for i, (pattern, text) in enumerate(SEARCHES):
        for flags in (0, 1, 6):
            (root / "search" / f"{i:02}-{flags}").write_bytes(search_seed(pattern, text, flags))
    # The segment fuzzer makes a valid segment by itself when given too little.
    (root / "segment" / "empty").write_bytes(b"\0")
    for i in range(4):
        (root / "postings" / f"list-{i}").write_bytes(bytes((k * 37 + i) % 256 for k in range(200 * (i + 1))) + bytes([i]))
    for i, (_, text) in enumerate(SEARCHES):
        # The haystack, long enough for several vectors, and then random choices.
        choices = bytes((k * 101 + i * 7) % 256 for k in range(120))
        (root / "finder" / f"{i:02}").write_bytes(text * 12 + b"\\x" + choices + bytes([i % 2]))
    # The planner fuzzer makes its patterns from random choices.
    for i in range(8):
        (root / "planner" / f"{i}").write_bytes(bytes((k * 73 + i * 31) % 256 for k in range(24 * (i + 1))))


if __name__ == "__main__":
    main()
