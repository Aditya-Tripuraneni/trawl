#!/usr/bin/env python3
"""Writes patterns with large counted repetitions for trawl-validate, one JSON
list per line: the pattern, and a text it matches.

usage: python3 counted_patterns.py COUNT [SEED] > counted.cases
       trawl-validate --long-lines --patterns counted.cases

A pattern such as "[a-z]{200}!" compiles to a program so large that the engine
has to search long lines in pieces. Most of these have an upper limit to the
length of a match, for which no line may be left out.
"""

import json
import random
import sys

# What is repeated: a pattern, and texts that it matches. Letters are missing
# from some, so that a match can stand out from the line around it.
UNITS = [
    (".", "aZ0 _-\u00e9\u4e2d"),
    ("[a-z]", "abkszn"),
    ("[^ ]", "aZ0_-\u00e9"),
    ("[^a]", "bZ0 \u4e2d"),
    ("\\w", "aZ0_"),
    ("\\d", "0189"),
    ("[ab]", "ab"),
    ("[sS]", "sS"),
    ("\\pL", "aZ\u00e9\u4e2d\u017f"),
    ("\\S", "aZ0-\u00e9"),
    ("(?:foo|ba)", ["foo", "ba"]),
    ("(?:[0-9a-f]{2} )", ["00 ", "7f ", "a9 "]),
    ("(?:x|yy?)", ["x", "y", "yy"]),
    ("(\\w,)", ["a,", "0,"]),
    ("\u00e9", ["\u00e9"]),
]
ENDS = ["", "!", "END", "\u4e2d", "\\b", "$", "!$", "[!?]", "\\W"]
END_TEXTS = {"\\b": "", "$": "", "!$": "!", "[!?]": "?", "\\W": "!"}
STARTS = ["", "", "", "^", "\\b", "#", "x=", "\\B", "\\A"]
START_TEXTS = {"^": "", "\\b": "", "\\B": "", "\\A": ""}
# Without an upper limit.
OPEN = [(".*", ["", "ab "]), ("\\s+", [" ", "  "]), ("[a-z]*", ["", "abc"]), ("x{3,}", ["xxx", "xxxxx"])]


class Generator:
    def __init__(self, seed):
        self.random = random.Random(seed)

    def counted(self):
        """One repetition of 50 to 1000, which is RE2's limit."""
        unit, texts = self.random.choice(UNITS)
        most = int(50 * 20 ** self.random.random())
        least = self.random.choice([most, most, most, 0, 1, most // 2, most - 1])
        times = f"{{{most}}}" if least == most else f"{{{least},{most}}}"
        if unit[-1] != "}" and self.random.random() < 0.1:
            # The same number of copies, but nested.
            inner = self.random.choice([2, 5, 10])
            most -= most % inner
            least = most
            unit, times = f"(?:{unit}{{{inner}}})", f"{{{most // inner}}}"
        # The longest match shows best whether the pieces overlap far enough.
        copies = self.random.choice([most, most, most, least, self.random.randint(least, most)])
        return unit + times, "".join(self.random.choices(texts, k=copies))

    def case(self):
        start, end = self.random.choice(STARTS), self.random.choice(ENDS)
        parts = [(start, START_TEXTS.get(start, start))]
        for _ in range(self.random.choices([1, 2, 3], [6, 3, 1])[0]):
            parts.append(self.counted())
            if self.random.random() < 0.25:
                pattern, texts = self.random.choice(OPEN)
                parts.append((pattern, self.random.choice(texts)))
        parts.append((end, END_TEXTS.get(end, end)))
        pattern = "".join(p for p, _ in parts)
        text = "".join(t for _, t in parts)
        kind = self.random.random()
        if kind < 0.1:
            pattern = "(?i)" + pattern
        elif kind < 0.2:
            pattern = self.random.choice([f"(?:{pattern}|needle)", f"needle|{pattern}"])
        return [pattern, text]


def main():
    count = int(sys.argv[1])
    generator = Generator(int(sys.argv[2]) if len(sys.argv) > 2 else 1)
    seen = set()
    while len(seen) < count:
        case = generator.case()
        if case[0] not in seen:
            seen.add(case[0])
            print(json.dumps(case))


if __name__ == "__main__":
    main()
