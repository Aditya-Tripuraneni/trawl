#!/usr/bin/env python3
"""Writes real files with very long lines, for trawl-index to read: minified
code, data tables, and what other programs generated.

The files come from the clones that bench/fetch.sh makes, at the commits listed
in bench/corpora.tsv, so the output is always the same. Nothing is fetched here.

usage: python3 -I long_lines.py [--bytes N] > long-lines.docs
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
import sample_repo  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parents[2]
# Between them they have web applications, scientific data and compilers' tests.
REPOS = ("kibana", "node", "webkit", "pytorch", "go", "cpython", "kubernetes", "mysql")
# Lines from the size at which patterns begin to be too complex for them, up to
# the size of the longest that the made lines of trawl-validate have.
SHORTEST, LONGEST = 16 << 10, 256 << 10
MAX_FILE = 512 << 10
# Of one extension in one repository. Test data often comes in hundreds of files
# that are all alike.
MAX_ALIKE = 2
# Files to look into for those. Only their text shows how long the lines are.
MAX_TRIES = 60


def pinned_commits():
    for line in (ROOT / "bench" / "corpora.tsv").read_text().splitlines():
        if line and not line.startswith("#"):
            name, _, _, commit, _ = line.split("\t")
            yield name, commit


def read_blobs(git_dir, blobs):
    """The contents of each blob, in order."""
    process = subprocess.Popen(["git", "--git-dir", git_dir, "cat-file", "--batch", "--buffer"],
                               stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    with process:
        # They are few enough for the pipe to hold all of their names.
        process.stdin.write(b"".join(blob + b"\n" for blob in blobs))
        process.stdin.close()
        for _ in blobs:
            size = int(process.stdout.readline().split()[2])
            yield process.stdout.read(size)
            process.stdout.read(1)
    if process.returncode != 0:
        sys.exit(f"git cat-file failed in {git_dir}")


def is_wanted(content):
    if b"\0" in content[:8000]:
        return False  # the ingester leaves out binary files, too
    return SHORTEST <= max(map(len, content.split(b"\n"))) <= LONGEST


def files_with_long_lines(git_dir, commit):
    """(path, content), taking turns between the extensions."""
    groups = collections.defaultdict(list)
    for path, blob, size in sample_repo.list_files(git_dir, commit):
        if SHORTEST <= size <= MAX_FILE:
            name = path.rpartition(b"/")[2]
            groups[name.partition(b".")[2].lower()].append((hashlib.sha256(path).digest(), path, blob))
    for extension in sorted(groups):
        tried = sorted(groups[extension])[:MAX_TRIES]
        found = 0
        for (_, path, _), content in zip(tried, read_blobs(git_dir, [blob for _, _, blob in tried])):
            if found < MAX_ALIKE and is_wanted(content):
                found += 1
                yield path, content


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bytes", type=int, default=4 << 20, help="how much text to write, about")
    args = parser.parse_args()
    commits = dict(pinned_commits())
    total = 0
    count = 0
    for repo in REPOS:
        git_dir = ROOT / "data" / "src" / f"{repo}.git"
        if not git_dir.is_dir():
            sys.exit(f"error: {git_dir} is missing; run bench/fetch.sh")
        # An equal share for each, so that the first do not take everything.
        share = args.bytes // len(REPOS)
        files = sorted(files_with_long_lines(git_dir, commits[repo]), key=lambda f: hashlib.sha256(f[0]).digest())
        for path, content in files:
            if len(content) <= share:
                share -= len(content)
                total += len(content)
                count += 1
                docstream.write(sys.stdout.buffer, repo, path, content)
    print(f"{count} files, {total} bytes", file=sys.stderr)


if __name__ == "__main__":
    main()
