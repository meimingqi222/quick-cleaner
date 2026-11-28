"""Print the docs/PITFALLS.md entries whose `Paths:` line covers the given files.

A `Paths:` line under a `## P<n>` heading lists backticked repo-relative
paths. An entry covers a file when one of them equals it, names a directory
containing it, or is a glob (`*`, `?`, `[...]`) matching it.

Usage: python scripts/pitfalls-for-path.py [--pitfalls docs/PITFALLS.md] PATH...
       python scripts/pitfalls-for-path.py --staged
"""
import argparse
import fnmatch
import re
import subprocess
import sys
from pathlib import Path

HEADING_RE = re.compile(r"^## (P\d+)\s*(.*)$")
PATHS_LINE_RE = re.compile(r"^Paths:\s*(.*)$")
NOTE_LINE_RE = re.compile(r"^Note:\s*(.+)$")
TOKEN_RE = re.compile(r"`([^`]+)`")


def parse_entries(pitfalls):
    """Return [(id, title, note, [patterns], line)] in file order."""
    entries = []
    for i, line in enumerate(pitfalls.read_text(encoding="utf-8-sig").splitlines(), 1):
        m = HEADING_RE.match(line)
        if m:
            entries.append([m.group(1), m.group(2), "", [], i])
            continue
        if not entries:
            continue
        n = NOTE_LINE_RE.match(line)
        if n:
            entries[-1][2] = n.group(1).strip()
            continue
        p = PATHS_LINE_RE.match(line)
        if p:
            entries[-1][3].extend(t.strip().strip("/") for t in TOKEN_RE.findall(p.group(1)))
    return entries


def covers(pattern, path):
    if any(c in pattern for c in "*?["):
        return fnmatch.fnmatchcase(path, pattern)
    return path == pattern or path.startswith(pattern + "/")


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--pitfalls", default="docs/PITFALLS.md")
    ap.add_argument("--staged", action="store_true", help="use the staged files")
    ap.add_argument("paths", nargs="*")
    args = ap.parse_args(argv)

    paths = list(args.paths)
    if args.staged:
        out = subprocess.run(
            ["git", "diff", "--cached", "--name-only", "--diff-filter=ACMRD"],
            capture_output=True, text=True, check=True).stdout
        paths += out.split()
    paths = [p.replace("\\", "/").removeprefix("./") for p in paths]

    hits = 0
    for pid, title, note, patterns, _ in parse_entries(Path(args.pitfalls)):
        matched = sorted({p for p in paths if any(covers(pat, p) for pat in patterns)})
        if not matched:
            continue
        hits += 1
        print(f"{pid} {title}")
        if note:
            print(f"    note:   {note}")
        print(f"    covers: {', '.join(matched)}")
    print(f"{hits} pitfall(s) cover {len(paths)} queried path(s)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
