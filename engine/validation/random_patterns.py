#!/usr/bin/env python3
"""Writes random patterns for trawl-validate, one JSON list per line.

usage: python3 random_patterns.py COUNT [SEED] > random.cases

Real patterns seldom combine the rarer parts of the syntax. These are short and
use few different letters, so that their parts often meet: alternatives that RE2
merges, classes it rewrites, assertions next to each other. With each come some
texts of the same letters; trawl-validate makes others that match.
"""

import json
import random
import sys

LETTERS = ["s", "S", "k", "K", "a", "b", "n", "N", "x", "_", "0", "-", " ", "\u017f", "\u212a", "\u00e9", "\u4e2d"]
WORDS = ["foo", "Mask", "kiosk", "sys", "a-b", "caf\u00e9"]
CLASSES = [
    "[sS]", "[Kk]", "[kK\\n]", "[aA]", "[s]", "[^s]", "[^sS]", "[a-r]", "[k-s]", "[A-S]", "[^a-z]", "[sk]", "[s\\x53]",
    "[a\u00e9]", "[^\u00e9]", "[\\d_]", "[\\W]", "[^\\w]", "[]a]", "[^]a]", "[a-]", "[[:alpha:]]", "[[:^alpha:]]",
    "[[:upper:]s]", "[^[:space:]]", "[\\pL]", "[^\\pL]", "[\u017f]", "[\\x{212A}k]",
]  # fmt: skip
ESCAPES = [
    ".", "\\d", "\\D", "\\w", "\\W", "\\s", "\\S", "\\pL", "\\PL", "\\p{Greek}", "\\C", "\\x73", "\\x{17F}", "\\.",
    "\\-", "\\Qs.\\E", "\\n",
]  # fmt: skip
ASSERTIONS = ["^", "$", "\\b", "\\B", "\\A", "\\z"]
GROUPS = ["(", "(", "(?:", "(?:", "(?:", "(?i:", "(?-i:", "(?s:", "(?-m:", "(?U:", "(?P<g>"]
FLAGS = ["(?i)", "(?-i)", "(?s)", "(?U)", "(?-m)"]
REPETITIONS = ["*", "+", "?", "{0}", "{1}", "{2}", "{4}", "{0,1}", "{1,2}", "{2,}", "{0,}"]


class Generator:
    def __init__(self, seed):
        self.random = random.Random(seed)

    def pattern(self):
        flags = self.random.choice(FLAGS) if self.random.random() < 0.1 else ""
        # A group name may be used only once.
        head, *rest = (flags + self.alternatives(depth=3)).split("(?P<g>")
        return head + "".join(f"(?P<g{i}>{part}" for i, part in enumerate(rest))

    def text(self):
        return "".join(self.random.choices(LETTERS + WORDS, k=self.random.randint(1, 5)))

    def alternatives(self, depth):
        count = self.random.choices([1, 2, 3, 4], [5, 3, 1, 1])[0]
        return "|".join(self.sequence(depth) for _ in range(count))

    def sequence(self, depth):
        count = self.random.choices([0, 1, 2, 3, 4], [1, 8, 8, 5, 2])[0]
        return "".join(self.repeated(depth) for _ in range(count))

    def repeated(self, depth):
        kind = self.random.random()
        if kind < 0.1:
            return self.random.choice(ASSERTIONS)
        if kind < 0.3 and depth > 0:
            atom = self.random.choice(GROUPS) + self.alternatives(depth - 1) + ")"
        elif kind < 0.55:
            atom = self.random.choice(CLASSES)
        elif kind < 0.65:
            atom = self.random.choice(ESCAPES)
        elif kind < 0.75:
            atom = self.random.choice(WORDS)
        else:
            atom = self.random.choice(LETTERS)
        if self.random.random() < 0.2:
            atom += self.random.choice(REPETITIONS)
            if self.random.random() < 0.2:
                atom += "?"
        return atom


def main():
    count = int(sys.argv[1])
    generator = Generator(int(sys.argv[2]) if len(sys.argv) > 2 else 1)
    seen = {""}
    while len(seen) <= count:
        pattern = generator.pattern()
        if pattern not in seen:
            seen.add(pattern)
            print(json.dumps([pattern] + [generator.text() for _ in range(3)]))


if __name__ == "__main__":
    main()
