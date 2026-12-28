#!/usr/bin/env python3
"""Writes a sample of a git repository's files, for trawl-index to read.

The sample depends only on the commit and the arguments. Files are taken in
turn from every combination of top directory and extension, so that it holds
much more than C, and a few large files are always in it.

usage: python3 -I sample_repo.py --git-dir DIR --commit HASH --bytes N [--large N] > sample.docs
"""

import argparse
import collections
import hashlib
import pathlib
import subprocess
import sys

sys.dont_write_bytecode = True  # keeps __pycache__ out of the repository
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import docstream  # noqa: E402

LARGE = 100 << 10


def list_files(git_dir, commit):
    """(path, blob, size) of every regular file."""
    out = subprocess.run(["git", "--git-dir", git_dir, "ls-tree", "-r", "-l", "-z", commit],
                         check=True, capture_output=True).stdout
    for entry in out.split(b"\0"):
        if entry:
            info, path = entry.split(b"\t", 1)
            mode, kind, blob, size = info.split()
            if kind == b"blob" and mode != b"120000":
                yield path, blob, int(size)


def choose(files, budget, large):
    """In an order that looks random but never changes."""
    files = sorted(files, key=lambda f: hashlib.sha256(f[0]).digest())
    chosen = [f for f in files if LARGE < f[2] < 4 * LARGE][:large]
    left = budget - sum(f[2] for f in chosen)
    groups = collections.defaultdict(list)
    for f in files:
        if f[2] <= LARGE:
            groups[f[0].split(b"/")[0], f[0].rpartition(b"/")[2].rpartition(b".")[2]].append(f)
    while any(groups.values()):
        for group in groups.values():
            if group:
                f = group.pop(0)
                if f[2] > left:
                    return chosen
                chosen.append(f)
                left -= f[2]
    return chosen


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--git-dir", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--bytes", type=int, required=True)
    parser.add_argument("--large", type=int, default=0, help="how many files over 100 KiB to include")
    args = parser.parse_args()
    chosen = choose(list_files(args.git_dir, args.commit), args.bytes, args.large)
    for path, blob, _ in chosen:
        content = subprocess.run(["git", "--git-dir", args.git_dir, "cat-file", "blob", blob],
                                 check=True, capture_output=True).stdout
        docstream.write(sys.stdout.buffer, "sample", path, content)
    print(f"{len(chosen)} files, {sum(f[2] for f in chosen)} bytes", file=sys.stderr)


if __name__ == "__main__":
    main()
