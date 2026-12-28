#!/usr/bin/env python3
"""Turns what fetch.sh got into input for trawl-validate, in data/regexes:

  production.json  regexes from published packages, one JSON string per line
  internet.json    regexes from Stack Overflow and RegExLib not in the above
  engines.json     patterns from the test suites of Go, RE2 and rust-lang/regex
  engines.docs     the texts of those test suites, one document each

usage: python3 -I prepare_patterns.py
"""

import bz2
import collections
import json
import pathlib
import re
import sys
import tomllib
import zipfile

sys.dont_write_bytecode = True  # keeps __pycache__ out of the repository
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import docstream  # noqa: E402

DATA = pathlib.Path(__file__).resolve().parents[2] / "data" / "regexes"
DOWNLOAD = DATA / "download"


class PatternSet:
    """Distinct patterns in order, and why others were left out."""

    def __init__(self):
        self.seen = {}
        self.dropped = collections.Counter()

    def add(self, pattern):
        if not isinstance(pattern, str):
            self.dropped["not a string"] += 1
            return
        try:
            pattern.encode()
        except UnicodeEncodeError:  # half a surrogate pair; no UTF-8 for it
            self.dropped["not valid Unicode"] += 1
            return
        if not pattern:
            self.dropped["empty"] += 1
        elif pattern in self.seen:
            self.dropped["duplicate"] += 1
        else:
            self.seen[pattern] = True

    def write(self, name):
        with open(DATA / name, "w", encoding="utf-8") as out:
            for pattern in self.seen:
                # U+2028 and the like stay escaped: one entry per line for any reader.
                out.write(json.dumps(pattern) + "\n")
        print(f"{name}: {len(self.seen)} patterns; left out: {dict(self.dropped)}")


def lingua_franca():
    production, internet = PatternSet(), PatternSet()
    with zipfile.ZipFile(DOWNLOAD / "linguafranca-v1.0.zip") as archive:
        members = {pathlib.PurePosixPath(n).name: n for n in archive.namelist()}
        with archive.open(members["uniq-regexes-8.json"]) as lines:
            for line in lines:
                production.add(json.loads(line)["pattern"])
        for name in ("internetSources-stackoverflow.json", "internetSources-regExLib.json"):
            with archive.open(members[name]) as lines:
                for line in lines:
                    for pattern in json.loads(line)["patterns"]:
                        if pattern in production.seen:
                            internet.dropped["in production.json"] += 1
                        else:
                            internet.add(pattern)
    production.write("production.json")
    internet.write("internet.json")


SIMPLE_ESCAPES = {"n": b"\n", "t": b"\t", "r": b"\r", "f": b"\f", "v": b"\v", "a": b"\a", "b": b"\b", "0": b"\0"}


def unescape(s):
    """The bytes meant by the inside of a Go, C++ or TOML-with-escapes string."""

    def replace(match):
        body = match[1]
        if body[0] == "x" and len(body) > 1:
            return bytes([int(body[1:], 16)])
        if body[0] in "uU" and len(body) > 1:
            return chr(int(body[1:], 16)).encode("utf-8", "surrogatepass")
        return SIMPLE_ESCAPES.get(body, body.encode())

    out = b""
    at = 0
    for match in re.finditer(r"\\(x[0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|U[0-9a-fA-F]{8}|.)", s, re.DOTALL):
        out += s[at : match.start()].encode() + replace(match)
        at = match.end()
    return out + s[at:].encode()


def add_bytes(patterns, raw):
    try:
        patterns.add(raw.decode())
    except UnicodeDecodeError:
        patterns.dropped["not valid UTF-8"] += 1


def go_re2_format(lines, patterns, texts):
    """re2-search.txt and re2-exhaustive.txt: blocks of quoted strings under
    "strings" and "regexps", the latter with results in between."""
    in_regexps = False
    for line in lines:
        line = line.rstrip("\n")
        if line in ("strings", "regexps"):
            in_regexps = line == "regexps"
        elif line.startswith('"'):
            value = unescape(line[1:-1])
            if in_regexps:
                add_bytes(patterns, value)
            else:
                texts[value] = True


def fowler_format(lines, patterns, texts):
    """The .dat files: flags, regex, text and result, separated by tabs."""
    previous = ""
    for line in lines:
        fields = [f for f in line.rstrip("\n").split("\t") if f]
        if line.startswith(("#", "NOTE")) or len(fields) < 3:
            continue
        flags, pattern, text = fields[:3]
        pattern = previous if pattern == "SAME" else pattern
        previous = pattern
        text = "" if text == "NULL" else text
        if "$" in flags:
            add_bytes(patterns, unescape(pattern))
            texts[unescape(text)] = True
        else:
            patterns.add(pattern)
            texts[text.encode()] = True


def rust_format(path, patterns, texts):
    for test in tomllib.loads(path.read_text(encoding="utf-8")).get("test", []):
        regexes = test["regex"] if isinstance(test["regex"], list) else [test["regex"]]
        for regex in regexes:
            patterns.add(regex)
        haystack = test["haystack"]
        texts[unescape(haystack) if test.get("unescape") else haystack.encode()] = True


def string_literals(source, patterns, texts):
    """Every string in a C++ test. Which are patterns and which are texts is not
    worth finding out: each serves as both."""
    for match in re.finditer(r'R"\((.*?)\)"|"((?:[^"\\\n]|\\.)*)"', source, re.DOTALL):
        value = match[1].encode() if match[1] is not None else unescape(match[2])
        add_bytes(patterns, value)
        texts[value] = True


def engines():
    patterns, texts = PatternSet(), {}
    go = DOWNLOAD / "go"
    with open(go / "re2-search.txt", encoding="utf-8") as lines:
        go_re2_format(lines, patterns, texts)
    with bz2.open(go / "re2-exhaustive.txt.bz2", "rt", encoding="utf-8") as lines:
        go_re2_format(lines, patterns, texts)
    for name in ("basic.dat", "repetition.dat", "nullsubexpr.dat"):
        with open(go / name, encoding="utf-8") as lines:
            fowler_format(lines, patterns, texts)
    for path in sorted((DOWNLOAD / "rust-regex" / "testdata").rglob("*.toml")):
        rust_format(path, patterns, texts)
    for path in sorted((DOWNLOAD / "re2" / "re2" / "testing").glob("*_test.cc")):
        string_literals(path.read_text(encoding="utf-8"), patterns, texts)
    patterns.write("engines.json")
    with open(DATA / "engines.docs", "wb") as out:
        for i, text in enumerate(texts):
            docstream.write(out, "engines", b"%d" % i, text)
    print(f"engines.docs: {len(texts)} texts")


if __name__ == "__main__":
    lingua_franca()
    engines()
