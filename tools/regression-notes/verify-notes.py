#!/usr/bin/env python3
"""Verify regression-notes tree: layout, format, status consistency, test binding.

Usage:
    python3 verify-notes.py [--notes-dir .agents/notes] [--repo-root .]
                            [--no-strict] [--allow-missing] [--seal] [--reseal]
                            [--strict-anchors] [--retired-prefix PATH/]
                            [--no-name-heuristic]
                            [--no-bare-resolution] [--find REGEX]
                            [--for-path PATH [...]] [--dump-anchors]
                            [--metrics] [--bound-changes|--stale [--base REF]]
                            [--suggest] [--staged] [--audit-commits [N]]
                            [--baseline FILE [--update-baseline]]
                            [--changed-only [--base HEAD]]
                            [--check-install]

Exit non-zero on any error. With --no-strict, a missing regression-test
path degrades to a warning; with --allow-missing, a missing notes directory
does not fail. --seal verifies the tree, then records every archived note's
SHA-256 in `archived/manifest.json` and is append-only: it adds missing entries
but never rewrites a recorded hash, so a note modified after sealing stays red
(fix forward with a new note). The digest is computed over LF-normalised content,
so a checkout's line endings never look like a modification. --reseal is the
explicit escape hatch for tooling migrations (for example a digest-algorithm
change): it rewrites the entries whose digest no longer matches and prints each
one, so the rewrite is visible in review. Once sealed, any later modification or
deletion of an archived note fails verification.

--find REGEX prints the notes matching REGEX and exits without verifying; use it
instead of an index file to locate the note that owns a decision.

--for-path PATH [...] prints the notes that cite each PATH -- a note cites a
file when a backticked repo-relative path in its body equals the path or names
a directory containing it -- and exits without verifying. This is an on-demand
reverse lookup, not a mandatory pre-edit step. Output is one entry per note
(title plus the first line of its decision), newest first, capped by --limit
(default 10); archived notes are counted but listed only with
--include-archived.

--dump-anchors prints every `path::anchor` bound in any ## Verification
section, one per line, and exits. Feed it to a repo-side check that intersects
the anchors with the real test list (`cargo test -- --list`, `pytest
--collect-only`, ...) so CI can catch a renamed test that survives as an
orphan substring. Notes under `archived/` are skipped: they are sealed and
frozen, so they cannot be edited to follow a renamed or retired test, and their
history may legitimately name tests that were later removed.

--retired-prefix PATH/ (repeatable) marks deliberately deleted code (the Rust
reference tree retired on 2026-11-01): a verification target or `path::anchor`
binding under one of these repo-relative prefixes is kept as history instead of
being reported missing. This is a repository extension -- upstream 0.9.0 has no
such flag, so re-apply it on every sync; see
`docs/agent-notes/implemented/process/2026-12-08-regression-notes-vendored-sync.md`.

--metrics prints an advisory note-debt report and exits: note volume by
lifecycle and class, test files cited by more than one note, bug-fix notes
whose verification names no test, and how often the supersede path is used. A
tree can pass the verifier while filling up with one-incident notes; this makes
that cost visible so it can be consolidated.

--bound-changes [--base REF], also available as --stale, lists notes whose bound
test file changed in the current diff but that were not themselves updated.
Advisory: it never fails the gate.

--suggest reviews the current diff for code changes without test changes and for
unchanged notes bound to changed tests. It is a non-blocking report, not a rule
that every code change needs a test or every test change needs a note. Pass
--staged to inspect only the index, as a pre-commit hook should.

--audit-commits [N] is an advisory scan of the last N commits (default 100,
0 = all history): it warns on commits whose subject looks like a fix and that
touched real code but added neither a note under --notes-dir nor a
test-looking file. It answers "how many recent fixes went unlocked" — the gap
the format gate cannot see, since it only verifies notes that exist. The
heuristic cannot distinguish a trivial fix from a non-trivial one, so findings
are printed as a report and never fail the gate; run it periodically or in a
non-blocking CI step.

Binding checks. `## Verification` may bind a note to one exact test by writing
`path::anchor`, e.g. `tests/test_login.py::test_retry_after_lockout`; the anchor
is checked as a plain substring of that file, so the grammar stays language
neutral. A token containing `::` is only treated as a binding when the part
before the first `::` resolves to an existing file, which keeps C++ scope
resolution (`std::filesystem`, `Class::Method`) out of the grammar without a
language list. Two further checks are heuristic and therefore warnings, never
errors: a backticked bare filename that resolves nowhere under the repo, and a
backticked `snake_case`/`Pascal_Case` identifier that is absent from every test
file the note cites (likely a renamed test).

Noise controls (all generic, all optional, gate stays red on errors only):
- `--baseline FILE` suppresses known warnings so a large tree can adopt the
  gate incrementally; `--update-baseline` (re)writes FILE from the current run
  and cannot be combined with `--changed-only`. Errors are never baselined.
- `--changed-only [--base HEAD]` limits *warnings* to notes changed versus git
  <base> (untracked files included); errors are always reported for the whole
  tree. Outside a git work tree it falls back to the full tree.
- A per-note `<!-- verify-disable: name-heuristic, bare-resolution, note-ref,
  anchor -->` (or `all`, parsed from fence-stripped prose with inline code
  spans removed) disables that
  warning for that note only. `anchor` never silences the `--strict-anchors`
  error form.
- Bare-filename resolution prefers `git ls-files` (respects .gitignore, much
  faster on monorepos) and falls back to a pruned directory walk.
"""

import argparse
import datetime
import hashlib
import json
import os
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path


def force_utf8_output():
    """Make stdout/stderr UTF-8 on every platform.

    A redirected child process on Windows encodes with the locale codepage, so
    a single non-ASCII byte in a message (an em dash, a CJK comment) reaches a
    UTF-8 reader as invalid bytes. Every consumer that decodes as UTF-8 then
    fails: this skill's own tests die in the subprocess reader thread and see
    `stdout=None`, a CI log mojibakes, a pre-commit hook piping to a file
    breaks. Reconfiguring makes the encoding a property of the tool instead of
    a property of the machine that happens to run it.
    """
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is None:
            continue
        try:
            reconfigure(encoding="utf-8")
        except (ValueError, OSError):
            pass


force_utf8_output()


def latest_civil_date():
    """Date-only records may have been authored anywhere, including UTC+14."""
    easternmost = datetime.timezone(datetime.timedelta(hours=14))
    return datetime.datetime.now(easternmost).date()

LIFECYCLES = ("proposed", "implemented", "rejected", "archived")
CLASSES = ("bug-fix", "spec-change", "feature", "architecture", "process", "testing", "simplification")
FILENAME_RE = re.compile(r"^(\d{4})-(\d{2})-(\d{2})-.+\.md$")
SKIP_NAMES = {"AGENTS.md", "CLAUDE.md", "README.md", "manifest.json"}
MANIFEST_NAME = "manifest.json"

# Per-lifecycle status line grammar.
STATUS_RE = {
    "proposed": re.compile(r"^Status: proposed$"),
    "implemented": re.compile(r"^Status: implemented$"),
    "rejected": re.compile(r"^Status: rejected — .+$"),
    "archived": re.compile(r"^Status: implemented$"),
}

# Required ## headings beyond the universal opener `## Problem`.
REQUIRED = {
    "proposed": ["Proposal", "Acceptance criteria", "Risks"],
    "implemented": ["Decision", "Consequences"],
    "rejected": ["Proposal", "Alternatives considered"],
    "archived": ["Decision", "Consequences"],
}

BANNED_IMPLEMENTED_HEADINGS = re.compile(
    r"^## (?:Proposal\b|Plan\b|Migration plan\b|Acceptance criteria\b)", re.I
)

# Backticked path-like token; only the ::anchor may contain spaces, not prose
# commands such as `python tests/test_login.py`. Anchors stay on one line.
TEST_RE = re.compile(r"`([^`\s]*[/\\][^`\s]*(?:::[^`\r\n]+)?)`")
PROVED_RE = re.compile(r"^Proved:\s*\S", re.M)

# Tokens that are machine-absolute, never repo-relative: URI schemes,
# Windows drives, UNC/verbatim paths, POSIX roots, %-vars, and registry
# hives. A `HKLM\SOFTWARE\Foo` or `C:\App` cited in prose is context, not a
# test target, and must never hit the existence check.
MACHINE_PATH_RE = re.compile(
    r"^(?:"
    r"[A-Za-z][A-Za-z0-9+.-]*://"       # URI scheme (https://, file://)
    r"|[A-Za-z]:[\\/]"                  # Windows drive (C:\, D:/)
    r"|\\\\"                            # UNC / verbatim (\\server, \\?\)
    r"|/"                               # POSIX absolute
    r"|%[A-Za-z_][A-Za-z0-9_]*%[\\/]"   # %WINDIR%\..., %APPDATA%\...
    r"|HKEY_[A-Z_]+[\\/]"               # registry hive, long form
    r"|HK(?:LM|CU|CR|U|CC|PD)[\\/]"     # registry hive, short form
    r")", re.I)

# Optional header lines naming a successor note. Both are validated for
# resolution, self-reference, and cycles; `Partly-superseded-by` additionally
# requires a `## Superseded` section so a partially replaced decision cannot be
# read as still-current authority.
SUPERSEDE_RE = re.compile(r"^(Partly-superseded-by|Superseded-by): (\S.*)$")

# `path::anchor`, split on the first `::`.
ANCHOR_SEP = "::"

# Backticked token shaped like a bare filename: a lowercase extension, which is
# what separates `SnapshotGeometry.cs` from a dotted code identifier or a rule ID
# (`Assert.False`, `rule.Execute`, `CheckTool.Engine.Tests`, `R01.G.01` all have a
# non-lowercase or numeric suffix and are therefore never candidates).
BARE_FILE_RE = re.compile(r"`([A-Za-z0-9_][A-Za-z0-9_.+-]*\.([a-z][a-z0-9]{1,7}))`")

# Extensions that make a bare token a *file citation* rather than an API member.
# This is a list of file extensions, not of languages: `Polygon.area` (an arcpy
# attribute) and `obj.value` are excluded because `area`/`value` are not here,
# while `SnapshotGeometry.cs` is included. Extend it when a project cites a file
# type that is missing, rather than weakening the check.
SOURCE_EXTS = frozenset({
    "c", "cc", "cfg", "clj", "conf", "cpp", "cs", "css", "csv", "cxx", "dart",
    "ex", "exs", "fs", "go", "h", "hpp", "hs", "htm", "html", "ini", "java",
    "jl", "js", "json", "jsonl", "jsx", "kt", "kts", "lua", "m", "md", "ml",
    "mm", "php", "pl", "properties", "ps1", "py", "r", "rb", "rs", "sass",
    "scala", "scss", "sh", "sql", "svelte", "swift", "toml", "ts", "tsx",
    "txt", "vue", "xml", "yaml", "yml",
})

# Backticked identifier shaped like a test name in the common `snake_case` /
# `Pascal_Case` convention. Heuristic only: it feeds a warning, never an error.
NAME_RE = re.compile(r"`([A-Za-z][A-Za-z0-9]*(?:_[A-Za-z0-9]+)+)`")

# Backticked note filename, i.e. a date-prefixed `.md`. Scanning the whole note
# (not just `## Verification`) catches a note citing another note that has since
# been renamed or deleted.
NOTE_REF_RE = re.compile(r"`(\d{4}-\d{2}-\d{2}-[A-Za-z0-9._-]+\.md)`")

# Directories never walked when resolving a bare filename.
PRUNE_DIRS = frozenset({
    ".git", ".hg", ".svn", "node_modules", "__pycache__", ".venv", "venv",
    ".tox", ".mypy_cache", ".pytest_cache", "bin", "obj", "target", "dist",
    "build", ".idea", ".vs", ".next", ".cache",
})
BARE_INDEX_CAP = 200_000

# Per-note opt-out: `<!-- verify-disable: name-heuristic, bare-resolution,
# note-ref, anchor -->` or `<!-- verify-disable: all -->`. Language neutral
# (an HTML comment inside Markdown) and scoped to one note, so a noisy legacy
# note does not force a global `--no-*` flag. Parsed from fence-stripped prose
# so a fenced usage example cannot disable its own note's checks. `anchor`
# only silences the warning form: under `--strict-anchors` a missing anchor is
# always an error (errors are never suppressible, same as the baseline).
DISABLE_RE = re.compile(r"<!--\s*verify-disable:\s*([A-Za-z0-9_,\s-]+)\s*-->")
DISABLE_TOKENS = frozenset({"name-heuristic", "bare-resolution", "note-ref", "anchor", "all"})

# Heuristic blob guard: only the first N chars of each cited test file feed the
# renamed-test-name check, so a huge snapshot/fixture cannot blow up memory.
HEURISTIC_BLOB_CAP = 1_000_000

BASELINE_VERSION = 2


def valid_date(year, month, day):
    try:
        return datetime.date(int(year), int(month), int(day))
    except ValueError:
        return None


def strip_fences(text):
    out, in_fence = [], False
    for line in text.splitlines():
        if line.strip().startswith("```"):
            in_fence = not in_fence
            continue
        if not in_fence:
            out.append(line)
    return out


def read_text_safe(path):
    try:
        return path.read_text(encoding="utf-8-sig", errors="ignore")
    except OSError:
        return ""


def looks_like_test_name(token):
    """`test_...` or a token carrying an uppercase letter, so prose identifiers
    like `read_only` or `or_default` do not trip the heuristic."""
    if "_" not in token:
        return False
    return token.startswith("test_") or any(c.isupper() for c in token)


def parse_disables(text):
    """Per-note `<!-- verify-disable: ... -->` tokens, intersected with the
    known set so typos fail silently open (a typo must not disable checks).
    Inline code spans are stripped first, so a backticked usage example
    cannot disable its own note's checks (fences are stripped by the caller)."""
    text = re.sub(r"`[^`\n]*`", "", text)
    found = set()
    for m in DISABLE_RE.finditer(text):
        for tok in re.split(r"[,\s]+", m.group(1).strip().lower()):
            if tok in DISABLE_TOKENS:
                found.add(tok)
    return found


def warning_key(warning, notes, repo):
    """Portable baseline key: run-local path prefixes become placeholders, so
    the same baseline works across machines. Only anchored occurrences are
    replaced (prefix followed by a path delimiter or punctuation), so a short
    `--notes-dir notes` never rewrites the `notes` inside `test_notes.py`.
    A trivial `.` root is skipped: relative-path output is already portable."""
    key = warning.replace(os.sep, "/")
    for prefix, name in ((str(notes), "$NOTES"), (str(repo), "$REPO")):
        if not prefix or prefix == ".":
            continue
        norm = prefix.replace(os.sep, "/")
        key = re.sub(re.escape(norm) + r"(?=[/:;\"'`\s]|$)", name, key)
    return key


def load_baseline(path):
    """Returns a set of keys, an empty set when absent, or None when malformed.

    A present but mismatched `version` is malformed (fail closed); a missing
    `version` is accepted so hand-written v0 baselines keep working.
    """
    if path is None:
        return set()
    p = Path(path)
    if not p.exists():
        return set()
    try:
        data = json.loads(p.read_text(encoding="utf-8-sig"))
    except (OSError, ValueError):
        return None
    if not isinstance(data, dict) or not isinstance(data.get("warnings"), list):
        return None
    if "version" in data and data["version"] != BASELINE_VERSION:
        return None
    return set(w for w in data["warnings"] if isinstance(w, str))


def get_changed_paths(repo_root, base, include_ignored=True):
    """Absolute changed paths versus git <base> (tracked diff + untracked).

    Both listings are made cwd-relative to `repo_root` (`diff --relative`,
    `ls-files`) so joining them onto `repo_root` is sound even when
    `repo_root` is a subdirectory of the work tree.

    `include_ignored` defaults to True because `--changed-only` uses this set
    only to decide warning membership, where wider is strictly more
    conservative (a git-ignored notes dir must never silence its own
    warnings). `--bound-changes` passes False: there the set decides whether a
    test changed, and an ignored `node_modules/` tree would drown the signal.

    Returns None when git is unavailable/fails, so callers fall back to the
    full tree instead of silently skipping notes.
    """
    try:
        diff = subprocess.run(
            ["git", "-C", str(repo_root), "diff", "--name-only",
             "--relative", "-z", base],
            capture_output=True, timeout=30)
        if diff.returncode != 0:
            return None
        others_args = ["git", "-C", str(repo_root), "ls-files", "--others"]
        if not include_ignored:
            others_args.append("--exclude-standard")
        others_args.append("-z")
        others = subprocess.run(others_args, capture_output=True, timeout=30)
        if others.returncode != 0:
            return None
        changed = set()
        for raw in (diff.stdout.split(b"\x00") + others.stdout.split(b"\x00")):
            if not raw:
                continue
            rel = raw.decode("utf-8", "ignore")
            if rel:
                changed.add((Path(repo_root) / rel).resolve())
        return changed
    except (OSError, ValueError, subprocess.SubprocessError):
        return None


def get_staged_paths(repo_root):
    """Absolute staged paths from `git diff --cached`, relative-safe.

    Pre-commit discovery must not be masked or polluted by unstaged and
    untracked changes that are outside the commit being prepared.
    """
    try:
        diff = subprocess.run(
            ["git", "-C", str(repo_root), "diff", "--cached", "--name-only",
             "--relative", "-z"],
            capture_output=True, timeout=30)
        if diff.returncode != 0:
            return None
        changed = set()
        for raw in diff.stdout.split(b"\x00"):
            if not raw:
                continue
            rel = raw.decode("utf-8", "ignore")
            if rel:
                changed.add((Path(repo_root) / rel).resolve())
        return changed
    except (OSError, ValueError, subprocess.SubprocessError):
        return None


class BareIndex:
    """Lazily built basename index for bare-filename resolution. Building it walks
    the repo, so it is only built once a bare candidate actually appears, and it
    reports None past the file cap instead of guessing."""

    def __init__(self, repo_root):
        self.repo_root = repo_root
        self._index = None
        self._exhausted = False

    def _from_git(self):
        """Fast path: `git ls-files` respects .gitignore and avoids walking
        ignored build trees; falls back to a walk outside a git work tree.
        Intentional difference: submodules/tarballs may resolve differently
        between the two paths; warnings-only impact, fail-open."""
        try:
            out = subprocess.run(
                ["git", "-C", str(self.repo_root), "ls-files", "-z",
                 "--cached", "--others", "--exclude-standard"],
                capture_output=True, timeout=30)
        except (OSError, ValueError, subprocess.SubprocessError):
            return None
        if out.returncode != 0:
            return None
        index, count = {}, 0
        for raw in out.stdout.split(b"\x00"):
            if not raw:
                continue
            name = raw.decode("utf-8", "ignore").rsplit("/", 1)[-1]
            if not name:
                continue
            index[name] = True
            count += 1
            if count > BARE_INDEX_CAP:
                self._exhausted = True
                return None
        return index

    def get(self):
        if self._index is None and not self._exhausted:
            git_index = self._from_git()
            if self._exhausted:
                # Over the cap on the fast path: report None without paying
                # for a second full walk that would exceed it too.
                return None
            if git_index is not None:
                self._index = git_index
                return self._index
            index, count = {}, 0
            for root, dirs, files in os.walk(self.repo_root):
                dirs[:] = [d for d in dirs if d not in PRUNE_DIRS]
                for name in files:
                    index[name] = True
                    count += 1
                    if count > BARE_INDEX_CAP:
                        self._exhausted = True
                        return None
            self._index = index
        return self._index


def parse_header(lines, lifecycle, path):
    """Validate the header block; returns (errors, supersedes).

    Header grammar: title, blank, `Status:`, optional `Archived:` (archived only),
    zero or more supersede lines, blank.
    """
    errors = []
    supersedes = []

    if not re.match(r"^# Agent Note: \S", lines[0]):
        errors.append(f"{path}: L1 must be `# Agent Note: <title>`")
    if lines[1].strip() != "":
        errors.append(f"{path}: L2 must be blank")

    want = STATUS_RE[lifecycle]
    if not want.match(lines[2].strip()):
        errors.append(
            f"{path}: L3 must match the `{lifecycle}/` status grammar ({want.pattern})"
        )

    i = 3
    if lifecycle == "archived":
        if len(lines) <= i:
            errors.append(f"{path}: archived notes need `Archived: YYYY-MM-DD` after `Status:`")
            return errors, supersedes
        archived_match = re.match(r"^Archived: (\d{4})-(\d{2})-(\d{2})$", lines[i].strip())
        if not archived_match:
            errors.append(f"{path}: L4 must be `Archived: YYYY-MM-DD`")
        else:
            archive_date = valid_date(*archived_match.groups())
            today = latest_civil_date()
            if not archive_date:
                errors.append(f"{path}: archived date is not a valid calendar date")
            elif archive_date > today:
                errors.append(f"{path}: archived date cannot be in the future")
        i += 1

    while i < len(lines):
        match = SUPERSEDE_RE.match(lines[i].strip())
        if not match:
            break
        supersedes.append((match.group(1), match.group(2).strip()))
        i += 1

    if i >= len(lines):
        errors.append(f"{path}: the header block must end with a blank line")
    elif lines[i].strip() != "":
        errors.append(
            f"{path}: L{i + 1} must be blank (the header block ends with a blank line)"
        )

    return errors, supersedes


def note_digest(path):
    """归档 note 的内容摘要，**行尾归一化后**再哈希。

    仓库以 LF 存 blob；Windows 检出（core.autocrlf）会把工作区写成 CRLF。
    按原始字节密封会让同一份内容在不同平台得出不同摘要——密封清单在
    Windows 上生成、在 Linux CI 复核时报「archived note was modified after
    sealing」（实际只是检出换行差异）。密封的语义是内容未变，行尾不算。
    """
    data = path.read_bytes().replace(b"\r\n", b"\n")
    return hashlib.sha256(data).hexdigest()


def is_retired(entry):
    """A manifest entry recording a deliberately retired (deleted) archived note:
    `{"retired": "YYYY-MM-DD", "reason": "...", "sha256": "<last digest>"}`.
    Plain string entries are live seals."""
    return isinstance(entry, dict) and "retired" in entry


def retired_prefixes(opts):
    """Repo-relative prefixes of deliberately deleted code (`--retired-prefix`).

    Repository extension: upstream 0.9.0 has no such concept. Roughly a hundred
    notes still cite the deleted Rust reference tree as the evidence they were
    written against; that citation is history, not a missing file, so it must
    neither error nor warn.
    """
    return tuple(getattr(opts, "retired_prefix", None) or ())


def is_retired_path(rel, retired):
    """True when `rel` names code under a `--retired-prefix` (never a decision
    about whether `rel` exists)."""
    return bool(retired) and rel.replace("\\", "/").startswith(retired)


def load_manifest(notes):
    """The archived-freeze manifest, or None when the file is not a JSON object."""
    path = notes / "archived" / MANIFEST_NAME
    if not path.exists():
        return {}
    try:
        data = json.loads(path.read_text(encoding="utf-8-sig"))
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def check_bound_tokens(path, text, repo_root, strict, opts, disables,
                        file_cache=None):
    """Check every `path::anchor` binding in `text`, whatever section holds it.

    Bindings rot wherever they live: a `## Verification` list, a `## Bound
    tests` list, a sentence in `## Decision`. Until this check existed only
    bug-fix `## Verification` was inspected, so every other class's list rotted
    unseen -- a package move left notes naming files that no longer existed.
    Only the explicit `path::anchor` form is a binding; a bare backticked path
    in prose stays a reference. A test that died with its feature is demoted to
    prose in the same change, because a binding must name a test that exists.

    Repository divergence: this function only ever inspects text *outside* a
    bug-fix `## Verification` section, and there a missing target file is an
    advisory warning, not a strict error. The vendored gate never blocked on
    prose citations, and committed notes record what was true when they were
    written; `## Verification` (check_verification) stays the blocking
    contract, and an anchor that is missing from a file that does exist stays
    an error under --strict-anchors.
    """
    errors, warnings = [], []
    if file_cache is None:
        file_cache = {}

    def cached_text(rel):
        if rel not in file_cache:
            file_cache[rel] = read_text_safe(repo_root / rel)
        return file_cache[rel]

    anchor_disabled = "anchor" in disables or "all" in disables
    seen = set()
    for token in TEST_RE.findall(text):
        left, sep, right = token.strip().partition(ANCHOR_SEP)
        if not sep or not right:
            continue
        left, right = left.strip(), right.strip()
        if (left, right) in seen:
            continue
        seen.add((left, right))
        if not (repo_root / left).is_file():
            if is_retired_path(left, retired_prefixes(opts)):
                # Deliberately deleted code: the binding is history, so it is
                # neither an error nor a warning (same rule as check_verification).
                continue
            # Name the whole binding, not just the file: one note often bound
            # several tests of a deleted file, and identical per-file lines
            # hide which anchor went with which.
            warnings.append(
                f"WARNING: {path}: binding target not found: `{left}::{right}` "
                f"(advisory outside `## Verification`; demote it to prose if the "
                f"test is gone)"
            )
            continue
        if right not in cached_text(left):
            msg = f"{path}: anchor `{right}` not found in `{left}`"
            if opts.strict_anchors:
                # Errors are never suppressible: a per-note `anchor` disable
                # only silences the warning form.
                errors.append("ERROR: " + msg)
            elif not anchor_disabled:
                warnings.append("WARNING: " + msg)
    return errors, warnings


def check_verification(path, ver, repo_root, strict, opts, bare_index,
                       disables=frozenset(), file_cache=None):
    """Validate a `## Verification` section. Returns (errors, warnings)."""
    errors, warnings = [], []
    if file_cache is None:
        file_cache = {}

    def cached_text(rel):
        if rel not in file_cache:
            file_cache[rel] = read_text_safe(repo_root / rel)
        return file_cache[rel]

    # Repository tightening: AGENTS.md requires the `Proved:` red-run line on
    # every `## Verification`; upstream 0.9.0 demoted its absence to a warning.
    if not PROVED_RE.search(ver):
        errors.append(
            f"{path}: `## Verification` must contain a `Proved:` line recording the red-run proof"
        )
    if ("<what you re-broke>" in ver
            or "<optional short red/green evidence" in ver):
        errors.append(f"{path}: `Proved:` line still carries the template placeholder")

    # `Proved:` lines cite evidence as well as tests: a backticked path on a
    # `Proved:` line that does not exist (e.g. `target/foo.log` that `cargo
    # clean` deletes) is evidence, so it must not fail a fresh clone — it gets
    # a warning instead. A `Proved:` token that does exist still counts as a
    # binding target like any other.
    proved_tokens = set()
    raw = []
    for line in ver.splitlines():
        found = [t.strip() for t in TEST_RE.findall(line)]
        raw.extend(found)
        if PROVED_RE.match(line):
            proved_tokens.update(found)

    targets, anchors = [], []
    for token in raw:
        if MACHINE_PATH_RE.match(token):
            continue
        left, sep, right = token.partition(ANCHOR_SEP)
        if sep and right and (repo_root / left).is_file():
            targets.append(left)
            anchors.append((left, right))
        else:
            targets.append(token)

    if not targets:
        errors.append(
            f"{path}: `## Verification` must reference at least one test path in backticks"
        )
        return errors, warnings

    evidence_missing = sorted({
        t.partition(ANCHOR_SEP)[0].strip()
        for t in proved_tokens
        if ":" not in t.partition(ANCHOR_SEP)[0]
        and not MACHINE_PATH_RE.match(t)
        and not (repo_root / t.partition(ANCHOR_SEP)[0]).exists()
    })
    if evidence_missing:
        warnings.append(
            f"WARNING: {path}: `Proved:` cites evidence not present in the "
            f"repo: {', '.join(evidence_missing)}; record the command, old revision, "
            f"failing assertion and fixed result inline, or retain a minimal "
            f"sanitized evidence excerpt (not the complete log)")

    # A target under a --retired-prefix names code that was deliberately
    # deleted (e.g. the retired Rust reference tree). The note keeps it as
    # history; its absence is expected, so it is neither an error nor a warning.
    retired = retired_prefixes(opts)
    missing = [t for t in targets
               if not (repo_root / t).exists() and t not in proved_tokens
               and not is_retired_path(t, retired)]
    if missing:
        msg = f"{path}: verification target(s) not found: {', '.join(missing)}"
        if strict:
            errors.append("ERROR: " + msg)
        else:
            warnings.append("WARNING: " + msg)

    if anchors:
        anchor_disabled = "anchor" in disables or "all" in disables
        for left, right in anchors:
            if right not in cached_text(left):
                msg = f"{path}: anchor `{right}` not found in `{left}`"
                if opts.strict_anchors:
                    # Errors are never suppressible: a per-note `anchor`
                    # disable only silences the warning form. Clean the
                    # binding before promoting a tree to --strict-anchors.
                    errors.append("ERROR: " + msg)
                elif not anchor_disabled:
                    warnings.append("WARNING: " + msg)

    if (not opts.no_name_heuristic and "name-heuristic" not in disables
            and "all" not in disables):
        cited = [(t, repo_root / t) for t in targets if (repo_root / t).is_file()]
        if cited:
            blob = "\n".join(cached_text(t)[:HEURISTIC_BLOB_CAP] for t, _ in cited)
            for token in sorted(set(NAME_RE.findall(ver))):
                if looks_like_test_name(token) and token not in blob:
                    warnings.append(
                        f"WARNING: {path}: `{token}` is cited in `## Verification` but absent "
                        f"from {', '.join(t for t, _ in cited)}; if it is a test name, cite "
                        f"`{cited[0][0]}::{token}` so the binding is checkable"
                    )

    if (not opts.no_bare_resolution and "bare-resolution" not in disables
            and "all" not in disables):
        # A dangling note reference (`2026-09-01-*.md`) is reported once by the
        # note-ref check; exclude it here so one token never yields two warnings.
        note_refs = set(NOTE_REF_RE.findall(ver))
        bare = sorted({tok for tok, ext in BARE_FILE_RE.findall(ver)
                       if ext in SOURCE_EXTS and tok not in note_refs})
        if bare:
            index = bare_index.get()
            if index is None:
                warnings.append(
                    f"WARNING: {path}: bare-filename resolution skipped (repo exceeds "
                    f"{BARE_INDEX_CAP} files)"
                )
            else:
                for token in bare:
                    if token not in index:
                        warnings.append(
                            f"WARNING: {path}: `{token}` is a bare filename that resolves "
                            f"nowhere under {repo_root}; cite a path"
                        )

    return errors, warnings


def check_file(path, lifecycle, cls, repo_root, strict, opts, bare_index,
             note_names=None, disables=None, file_cache=None):
    """Returns (errors, warnings, supersedes)."""
    errors, warnings = [], []
    try:
        text = path.read_text(encoding="utf-8-sig")
    except (OSError, UnicodeDecodeError) as e:
        return [f"{path}: cannot read: {e}"], [], []

    if disables is None:
        disables = parse_disables("\n".join(strip_fences(text)))

    lines = text.splitlines()
    if len(lines) < 4:
        return [f"{path}: header block too short"], [], []
    header_errors, supersedes = parse_header(lines, lifecycle, path)
    errors.extend(header_errors)

    # Exactly one Status: line in the entire prose, and it matches the header.
    prose = strip_fences(text)
    status_lines = [ln for ln in prose if ln.startswith("Status:")]
    if len(status_lines) != 1:
        errors.append(f"{path}: exactly one `Status:` line required")
    elif lines and status_lines[0] != lines[2]:
        errors.append(f"{path}: the only `Status:` line must be L3")

    h2s = [ln.strip()[3:].strip() for ln in prose if ln.startswith("## ")]
    if not h2s or h2s[0] != "Problem":
        errors.append(f"{path}: body must open with `## Problem`")

    for sec in REQUIRED[lifecycle]:
        if sec not in h2s:
            errors.append(f"{path}: missing `## {sec}` for `{lifecycle}/`")

    # Repository tightening: every note records the alternative it rejected;
    # upstream 0.9.0 made `## Alternatives considered` optional.
    if "Alternatives considered" not in h2s:
        errors.append(f"{path}: missing mandatory `## Alternatives considered`")

    if lifecycle in ("implemented", "archived"):
        for h2 in h2s:
            if BANNED_IMPLEMENTED_HEADINGS.match(f"## {h2}"):
                errors.append(
                    f"{path}: `{h2}` is a proposal-era heading; implemented/archived notes state what is"
                )

    if any(kind == "Partly-superseded-by" for kind, _ in supersedes) and "Superseded" not in h2s:
        errors.append(
            f"{path}: `Partly-superseded-by` requires a `## Superseded` section stating "
            f"what still holds and what no longer does"
        )

    if lifecycle in ("implemented", "archived"):
        # Bindings are checked wherever they appear, for every class. A
        # proposal may name tests that do not exist yet, so only shipped notes
        # are checked.
        body = "\n".join(prose)
        outside = body
        if cls == "bug-fix":
            if "Verification" not in h2s:
                errors.append(f"{path}: bug-fix notes require `## Verification`")
            else:
                # check_verification owns the ## Verification section (its
                # targets, the Proved: line, the heuristics); `outside` is the
                # rest of the prose, so a binding in ## Consequences rots as
                # loudly as one in the list.
                head, _sep, tail = body.partition("## Verification")
                ver = re.split(r"^## ", tail, maxsplit=1, flags=re.M)[0]
                outside = head + tail[len(ver):]
                e, w = check_verification(path, ver, repo_root, strict, opts,
                                          bare_index, disables, file_cache)
                errors.extend(e)
                warnings.extend(w)
        e, w = check_bound_tokens(path, outside, repo_root, strict, opts,
                                  disables, file_cache)
        errors.extend(e)
        warnings.extend(w)

    if note_names is not None and "note-ref" not in disables and "all" not in disables:
        for ref in sorted(set(NOTE_REF_RE.findall(text))):
            if ref != path.name and ref not in note_names:
                warnings.append(
                    f"WARNING: {path}: references note `{ref}`, which is not in this tree "
                    f"(renamed or deleted?)"
                )

    # Filename date must be a real calendar date and not in the future.
    filename_match = FILENAME_RE.match(path.name)
    if filename_match:
        file_date = valid_date(*filename_match.groups())
        today = latest_civil_date()
        if not file_date:
            errors.append(f"{path}: filename date is not a valid calendar date")
        elif file_date > today:
            errors.append(f"{path}: filename date cannot be in the future")
        elif lifecycle == "archived":
            archive_match = re.match(r"^Archived: (\d{4})-(\d{2})-(\d{2})$", lines[3].strip() or "")
            if archive_match:
                archive_date = valid_date(*archive_match.groups())
                if archive_date and file_date and archive_date < file_date:
                    errors.append(
                        f"{path}: archived date `{lines[3].strip()}` is before filename date `{path.name[:10]}`"
                    )

    return errors, warnings, supersedes


def check_supersede_graph(notes, edges):
    """Validate every supersede pointer: resolution, self-reference, cycles, and
    the archived-folder expectation for a fully superseded note."""
    errors = []
    by_name = {}
    for md, lifecycle, _cls in notes:
        by_name.setdefault(md.name, (md, lifecycle))

    graph = {}
    for src_name, kind, target, src_lifecycle in edges:
        if target == src_name:
            errors.append(f"{src_name}: `{kind}: {target}` points at itself")
            continue
        if target not in by_name:
            errors.append(
                f"{src_name}: `{kind}: {target}` does not resolve to a note in this tree"
            )
            continue
        if kind == "Superseded-by" and src_lifecycle != "archived":
            errors.append(
                f"{src_name}: `Superseded-by` is set but the note is not under `archived/`; "
                f"a fully superseded note is consolidated into its successor and archived"
            )
        graph.setdefault(src_name, []).append(target)

    # Cycle detection over the supersede graph.
    WHITE, GREY, BLACK = 0, 1, 2
    colour = {}

    def visit(node, stack):
        colour[node] = GREY
        stack.append(node)
        for nxt in graph.get(node, []):
            if colour.get(nxt, WHITE) == GREY:
                loop = stack[stack.index(nxt):] + [nxt]
                errors.append("supersede cycle: " + " -> ".join(loop))
            elif colour.get(nxt, WHITE) == WHITE:
                visit(nxt, stack)
        stack.pop()
        colour[node] = BLACK

    for node in sorted(graph):
        if colour.get(node, WHITE) == WHITE:
            visit(node, [])

    return errors


def find_notes(notes, pattern):
    """Print notes matching `pattern` (title, body, or filename)."""
    rx = re.compile(pattern, re.I)
    hits = 0
    for top in sorted(p for p in notes.iterdir() if p.is_dir() and p.name in LIFECYCLES):
        for second in sorted(p for p in top.iterdir() if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                text = read_text_safe(md)
                if not (rx.search(md.name) or rx.search(text)):
                    continue
                hits += 1
                lines = text.splitlines()
                title = lines[0][len("# Agent Note: "):] if lines and lines[0].startswith("# Agent Note: ") else md.name
                decision = ""
                if "## Decision" in lines:
                    rest = lines[lines.index("## Decision") + 1:]
                    decision = next((l.strip() for l in rest if l.strip()), "")
                print(md.relative_to(notes).as_posix())
                print(f"    title:    {title}")
                if decision:
                    print(f"    decision: {decision[:160]}")
                for target in TEST_RE.findall(text):
                    print(f"    test:     {target.strip()}")
                print()
    print(f"{hits} note(s) matched `{pattern}`")
    return 0


def _norm_repo_path(token):
    """Normalize a backticked repo-relative path token to lowercase posix
    parts; None when the token is not a usable path (URL, absolute,
    registry hive, `..`, or a `path::anchor` remainder)."""
    token = token.partition(ANCHOR_SEP)[0].strip()
    if not token or ":" in token or token.startswith(("/", "\\", "~")):
        return None
    if MACHINE_PATH_RE.match(token):
        return None
    parts = [p for p in re.split(r"[/\\]+", token) if p not in ("", ".")]
    if not parts or any(p == ".." for p in parts):
        return None
    return tuple(p.lower() for p in parts)


def _note_summary(text, fallback):
    """(title, first line of the decision) for compact listings."""
    lines = text.splitlines()
    title = lines[0][len("# Agent Note: "):] if lines and lines[0].startswith("# Agent Note: ") else fallback
    decision = ""
    for heading in ("## Decision", "## Proposal"):
        if heading in text:
            for ln in text.split(heading, 1)[1].splitlines():
                ln = ln.strip()
                if ln.startswith("## "):
                    break
                if ln:
                    decision = ln
                    break
            break
    if len(decision) > 110:
        decision = decision[:107].rstrip() + "..."
    return title, decision


def notes_citing(notes, paths, include_archived=True):
    """Notes whose body cites any of PATHS (a backticked repo-relative path equal
    to a queried path or naming a directory containing it), newest first.

    Returns dicts with rel, lifecycle, title, decision, and matched paths.
    Shared by `--for-path` and the duplicate check in new-note.py.
    """
    wanted = [(raw, norm) for raw in paths
              for norm in [_norm_repo_path(raw)] if norm is not None]
    hits = []
    if not wanted or not notes.is_dir():
        return hits
    for top in sorted(p for p in notes.iterdir() if p.is_dir() and p.name in LIFECYCLES):
        if top.name == "archived" and not include_archived:
            continue
        for second in sorted(p for p in top.iterdir() if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                if md.name.endswith(".zh.md") or md.name in SKIP_NAMES:
                    continue
                text = read_text_safe(md)
                cited = {norm for token in TEST_RE.findall(text)
                         for norm in [_norm_repo_path(token)] if norm}
                matched = [raw for raw, norm in wanted
                           if any(norm == c or norm[: len(c)] == c for c in cited)]
                if not matched:
                    continue
                title, decision = _note_summary(text, md.name)
                hits.append({"rel": md.relative_to(notes).as_posix(), "name": md.name,
                             "lifecycle": top.name, "title": title,
                             "decision": decision, "matched": matched})
    # Filenames start with yyyy-mm-dd, so the basename orders by date.
    hits.sort(key=lambda h: h["name"], reverse=True)
    return hits


def covered_notes(notes, paths, limit=10, include_archived=False):
    """Print the notes citing each PATH, newest first, one compact entry each.

    Archived notes are history, not current locks, so they are counted but not
    listed unless asked for. The listing is capped so a hot file with hundreds
    of notes still yields something an agent will actually read.
    """
    for raw in paths:
        if _norm_repo_path(raw) is None:
            print(f"{raw}: not a repo-relative path, skipped")
    hits = notes_citing(notes, paths, include_archived=True)
    archived = [h for h in hits if h["lifecycle"] == "archived"]
    shown = hits if include_archived else [h for h in hits if h["lifecycle"] != "archived"]
    label = {"implemented": "locks", "archived": "history",
             "proposed": "proposed", "rejected": "rejected"}
    listed = shown if limit <= 0 else shown[:limit]
    for h in listed:
        print(f"[{label.get(h['lifecycle'], h['lifecycle'])}] {h['rel']}: {h['title']}")
        if h["decision"]:
            print(f"    {h['decision']}")
    rest = len(shown) - len(listed)
    if rest:
        print(f"... and {rest} more; narrow with --find REGEX, or pass --limit 0")
    if archived and not include_archived:
        print(f"({len(archived)} archived note(s) also cite these paths; --include-archived lists them)")
    print(f"{len(shown)} note(s) cite {len(paths)} queried path(s)")
    return 0


def dump_anchors(notes):
    """Print every `path::anchor` bound in a ## Verification section.

    Archived notes are skipped: they are sealed (see the manifest) and therefore
    cannot be edited to follow a renamed or retired test — the seal, not the live
    test list, is what keeps them honest. Their anchors may legitimately name
    tests that were later removed.
    """
    count = 0
    for top in sorted(p for p in notes.iterdir() if p.is_dir() and p.name in LIFECYCLES):
        if top.name == "archived":
            continue
        for second in sorted(p for p in top.iterdir() if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                text = "\n".join(strip_fences(read_text_safe(md)))
                if "## Verification" not in text:
                    continue
                ver = text.split("## Verification", 1)[1]
                for token in TEST_RE.findall(ver):
                    left, sep, right = token.strip().partition(ANCHOR_SEP)
                    if sep and right:
                        count += 1
                        print(f"{left.strip()}::{right.strip()}")
    print(f"{count} anchor(s)", file=sys.stderr)
    return 0


def metrics(notes):
    """Advisory note-debt report: volume, hot files and duplicate bindings.

    The verifier can keep a tree consistent while it grows into a pile of
    one-incident notes. This report makes that cost visible: which files many
    notes cite, which bug-fix notes are not actually bound to a test, and how
    often the supersede path is used. It never fails.
    """
    by_lifecycle = Counter()
    by_class = Counter()
    test_files = Counter()
    bug_without_test = []
    supersedes = 0

    for top in sorted(p for p in notes.iterdir()
                      if p.is_dir() and p.name in LIFECYCLES):
        for second in sorted(p for p in top.iterdir()
                             if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                if md.name.endswith(".zh.md") or md.name in SKIP_NAMES:
                    continue
                text = "\n".join(strip_fences(read_text_safe(md)))
                by_lifecycle[top.name] += 1
                if top.name == "archived":
                    # Archived notes are history, not live locks; --for-path
                    # already excludes them by default, and counting them here
                    # would hide whether a merge actually reduced the live set.
                    continue
                by_class[second.name] += 1
                header = "\n".join(text.splitlines()[:6])
                if ("Superseded-by:" in header
                        or "Partly-superseded-by:" in header):
                    supersedes += 1
                seen = set()
                for token in TEST_RE.findall(text):
                    left = token.partition(ANCHOR_SEP)[0].strip()
                    if left in seen:
                        continue
                    seen.add(left)
                    if TESTY_RE.search(left):
                        test_files[left] += 1
                if (second.name == "bug-fix"
                        and top.name in ("implemented", "proposed")):
                    ver = (text.split("## Verification", 1)[1]
                           if "## Verification" in text else "")
                    bound = [t.partition(ANCHOR_SEP)[0].strip()
                             for t in TEST_RE.findall(ver)]
                    if not any(TESTY_RE.search(t) for t in bound):
                        bug_without_test.append(
                            md.relative_to(notes).as_posix())

    total = sum(by_lifecycle.values())
    print(f"notes: {total} ("
          + ", ".join(f"{k} {v}" for k, v in sorted(by_lifecycle.items()))
          + ")")
    print("by class: "
          + ", ".join(f"{k} {v}" for k, v in by_class.most_common()))
    hot = [(f, n) for f, n in test_files.most_common() if n > 1]
    print(f"test files cited by more than one note: {len(hot)}")
    for f, n in hot[:10]:
        print(f"  {n:3d}  {f}")
    if len(hot) > 10:
        print(f"  ... and {len(hot) - 10} more")
    print(f"bug-fix notes without a tests/ path: {len(bug_without_test)}")
    for rel in bug_without_test[:5]:
        print(f"  {rel}")
    if len(bug_without_test) > 5:
        print(f"  ... and {len(bug_without_test) - 5} more")
    print(f"supersede pointers: {supersedes}")
    return 0


def hot_bindings(notes, limit):
    """Error when more than `limit` live notes bind the same test file.

    `--metrics` has always reported which files many notes cite; nothing ever
    acted on it, and the report is advisory by design. This turns the hottest
    number into a gate: a file bound by four notes makes every edit to it read
    four notes, which is exactly how a corpus becomes the pile of one-incident
    notes nobody reads. Crossing the threshold is an error, not a warning,
    because the fix is a decision (consolidate under the mechanism note), not
    a cleanup. Only `implemented/` notes count: a proposal names tests that may
    not exist yet, a rejected note never shipped, and an archived note is
    sealed history that cannot be edited to follow a consolidation.

    Only a `path::anchor` binding counts. A bare mention -- `./test -run ...`
    in a `Proved:` line, a path named in prose -- is not a lock on that file:
    no consolidation can remove it, so counting mentions made the gate fire on
    the test *runner* (which nearly every note's Proved line names) and on
    prose, where the gate's remedy does not apply. The reading cost of a
    mention is what `--for-path` reports; this gate is about bindings.
    """
    if limit <= 0:
        return []
    bound = {}
    for top in sorted(p for p in notes.iterdir()
                      if p.is_dir() and p.name in LIFECYCLES):
        # Only shipped notes are locks. A proposal names tests that may not
        # exist yet and a rejected one never shipped; counting either would
        # make an idea look like an obligation. Archived notes are sealed
        # history and cannot be consolidated, so they never count either.
        if top.name != "implemented":
            continue
        for second in sorted(p for p in top.iterdir()
                             if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                if md.name.endswith(".zh.md") or md.name in SKIP_NAMES:
                    continue
                text = "\n".join(strip_fences(read_text_safe(md)))
                rel = md.relative_to(notes).as_posix()
                seen = set()
                for token in TEST_RE.findall(text):
                    left, sep, right = token.strip().partition(ANCHOR_SEP)
                    if not sep or not right:
                        continue  # a mention, not a binding
                    left = left.strip()
                    if left in seen or not TESTY_RE.search(left):
                        continue
                    seen.add(left)
                    bound.setdefault(left, set()).add(rel)
    errors = []
    for path in sorted(bound):
        citing = sorted(bound[path])
        if len(citing) > limit:
            errors.append(
                f"{path}: bound by {len(citing)} notes (limit {limit}): "
                + ", ".join(citing)
                + "; consolidate them into one note per mechanism "
                  "(`new-note.py --archive OLD.md --successor NEW.md`), or pass "
                  "--max-bindings N if the sharing is deliberate")
    return errors


def bound_changes(notes, repo, base, staged=False):
    """Advisory: notes whose bound test changed in this diff but that were not
    updated in it.

    This file-level overlap is a review prompt, not proof of a stale note.
    Update the note only if its decision, contract or binding changed; an
    unrelated test addition or formatting change needs no note edit.
    """
    changed = (get_staged_paths(repo) if staged
               else get_changed_paths(repo, base, include_ignored=False))
    if changed is None:
        print("bound-changes: git unavailable; cannot read the diff",
              file=sys.stderr)
        return 1
    scope = "the staged index" if staged else base
    repo_resolved = repo.resolve()
    changed_rel = set()
    for path in changed:
        try:
            changed_rel.add(path.relative_to(repo_resolved).as_posix())
        except ValueError:
            continue
    changed_tests = {p for p in changed_rel if TESTY_RE.search(p)}
    if not changed_tests:
        print(f"bound-changes: no changed test file versus {scope}")
        return 0
    try:
        notes_rel = notes.resolve().relative_to(repo_resolved).as_posix()
    except (OSError, ValueError):
        notes_rel = notes.as_posix()
    note_prefix = notes_rel.rstrip("/") + "/"

    stale = []
    for top in sorted(p for p in notes.iterdir()
                      if p.is_dir() and p.name in LIFECYCLES):
        if top.name == "archived":
            continue
        for second in sorted(p for p in top.iterdir()
                             if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                if md.name.endswith(".zh.md") or md.name in SKIP_NAMES:
                    continue
                rel = note_prefix + md.relative_to(notes).as_posix()
                if rel in changed_rel:
                    continue
                text = "\n".join(strip_fences(read_text_safe(md)))
                if "## Verification" not in text:
                    continue
                cited = {t.partition(ANCHOR_SEP)[0].strip()
                         for t in TEST_RE.findall(
                             text.split("## Verification", 1)[1])}
                overlap = sorted(cited & changed_tests)
                if overlap:
                    stale.append((rel, overlap))

    for rel, paths in stale:
        print(f"WARNING: {rel} binds {', '.join(paths)}, which changed versus "
              f"{scope}; review whether its contract or binding changed; "
              f"leave unchanged if still accurate")
    print(f"{len(stale)} note(s) bind changed test(s); "
          f"{len(changed_tests)} test file(s) changed versus {scope}")
    return 0


FIXISH_RE = re.compile(
    r"\b(?:fix(?:e[sd])?|bug(?:fix)?|regress\w*|revert|hotfix|patch)\b", re.I)
TESTY_RE = re.compile(
    r"(^|/)(tests?|__tests__|spec)(/|$)|(_test|\.test|\.spec)\.[a-z0-9]+$|"
    r"(^|/)test_[^/]*\.[a-z0-9]+$", re.I)
DOCPATH_RE = re.compile(r"(^|/)docs?/|\.(md|markdown|rst|txt|adoc)$", re.I)


def suggest(notes, repo, base, staged=False):
    """Non-blocking change review: test gaps and notes worth re-reading.

    This is deliberately a report, not a gate. A code change without a test may
    be documentation, generated code, or a refactor; a changed test may be an
    unrelated addition. The output asks for review instead of inventing a rule.
    """
    changed = (get_staged_paths(repo) if staged
               else get_changed_paths(repo, base, include_ignored=False))
    if changed is None:
        print("suggest: git unavailable; cannot inspect the current diff")
        return 0
    scope = "the staged index" if staged else base
    repo_resolved = repo.resolve()
    changed_rel = set()
    for path in changed:
        try:
            changed_rel.add(path.relative_to(repo_resolved).as_posix())
        except ValueError:
            continue
    if not changed_rel:
        print(f"suggest: no changes versus {scope}")
        return 0

    try:
        notes_rel = notes.resolve().relative_to(repo_resolved).as_posix()
    except (OSError, ValueError):
        notes_rel = notes.as_posix()
    notes_prefix = notes_rel.rstrip("/") + "/"
    changed_tests = {p for p in changed_rel if TESTY_RE.search(p)}
    changed_code = {
        p for p in changed_rel
        if not TESTY_RE.search(p)
        and not DOCPATH_RE.search(p)
        and not p.startswith(notes_prefix)
    }

    if not changed_code and not changed_tests:
        print("suggest: documentation/notes-only changes; no test or note suggestion")
        return 0
    if changed_code and not changed_tests:
        print("SUGGEST: code changed without a test file; add or update a regression "
              "test if behavior changed")
    if changed_code and changed_tests:
        print("INFO: code and tests changed; no note is required unless this encodes "
              "a non-obvious decision")

    stale = []
    for top in sorted(p for p in notes.iterdir()
                      if p.is_dir() and p.name in LIFECYCLES):
        if top.name == "archived":
            continue
        for second in sorted(p for p in top.iterdir()
                             if p.is_dir() and p.name in CLASSES):
            for md in sorted(second.glob("*.md")):
                if md.name.endswith(".zh.md") or md.name in SKIP_NAMES:
                    continue
                rel = notes_prefix + md.relative_to(notes).as_posix()
                if rel in changed_rel:
                    continue
                text = "\n".join(strip_fences(read_text_safe(md)))
                if "## Verification" not in text:
                    continue
                cited = {t.partition(ANCHOR_SEP)[0].strip()
                         for t in TEST_RE.findall(
                             text.split("## Verification", 1)[1])}
                overlap = sorted(cited & changed_tests)
                if overlap:
                    stale.append((rel, overlap))
    for rel, paths in stale:
        print(f"REVIEW: {rel} binds changed test(s) {', '.join(paths)}; "
              "leave it unchanged if still accurate")
    if changed_tests and not stale:
        print("OK: no unchanged note binds a changed test")
    return 0


def _audit_paths(repo, sha):
    """Files touched by a commit (paths repo-relative, posix)."""
    try:
        r = subprocess.run(
            ["git", "-C", str(repo), "diff-tree", "--no-commit-id",
             "--name-only", "-r", "--root", sha],
            capture_output=True, encoding="utf-8", errors="replace",
            timeout=30)
    except (OSError, subprocess.TimeoutExpired):
        return []
    if r.returncode != 0:
        return []
    return [l.strip() for l in r.stdout.splitlines() if l.strip()]


def audit_commits(notes, repo, limit):
    """Heuristic 'should have had a note' scan over recent history.

    Flags commits whose subject looks like a fix AND which touched real code
    but added neither a note nor a test-looking file. A fix that ships a
    regression test is already locked by that test; the skill's default for a
    routine fix is a test plus a clear commit message, so a note is not owed.
    Advisory only — the heuristic cannot tell a trivial fix from a non-trivial
    one, so output is a report, never a gate failure. Returns 0 always.
    """
    try:
        notes_rel = notes.resolve().relative_to(repo.resolve()).as_posix()
    except (OSError, ValueError):
        print(f"notes dir {notes} is not inside repo root {repo}; "
              f"cannot audit commits against it")
        return 0
    notes_prefix = notes_rel.rstrip("/") + "/"
    try:
        inside = subprocess.run(
            ["git", "-C", str(repo), "rev-parse", "--is-inside-work-tree"],
            capture_output=True, encoding="utf-8", errors="replace",
            timeout=15)
    except (OSError, subprocess.TimeoutExpired):
        inside = None
    if inside is None or inside.returncode != 0:
        print(f"{repo} is not a git work tree; --audit-commits needs history")
        return 0

    log_args = ["git", "-C", str(repo), "log", "--no-merges",
                "--format=%H%x09%s"]
    if limit and limit > 0:
        log_args += ["-n", str(limit)]
    try:
        r = subprocess.run(log_args, capture_output=True, encoding="utf-8",
                           errors="replace", timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        print("git log failed", file=sys.stderr)
        return 1
    if r.returncode != 0:
        print(f"git log failed: {r.stderr.strip()}", file=sys.stderr)
        return 1

    flagged, fixish, skipped, noted, tested = [], 0, 0, 0, 0
    for line in r.stdout.splitlines():
        if "\x09" not in line:
            continue
        sha, subject = line.split("\x09", 1)
        if not FIXISH_RE.search(subject):
            continue
        fixish += 1
        paths = _audit_paths(repo, sha)
        touched_note = any(p.startswith(notes_prefix) and p.endswith(".md")
                           for p in paths)
        if touched_note:
            noted += 1
            continue
        code = [p for p in paths
                if not TESTY_RE.search(p) and not DOCPATH_RE.search(p)
                and not p.startswith(notes_prefix)]
        tests = [p for p in paths if TESTY_RE.search(p)]
        if not code:
            # docs-only or test-only "fix" commits carry no behavior change.
            skipped += 1
            continue
        if tests:
            # A regression test is the default lock for a routine fix; only a
            # note-less, test-less behavior change is a candidate for a note.
            tested += 1
            continue
        short = sha[:10]
        flagged.append(
            f"{short} {subject} -- touched code but no note and no test file "
            f"({code[0]}{'...' if len(code) > 1 else ''})")

    for f in flagged:
        print(f"WARNING: {f}")
    print(f"{fixish} fix-looking commit(s) scanned "
          f"({'all history' if not limit or limit <= 0 else f'last {limit}'}), "
          f"{noted} carried a note, {tested} carried a test, "
          f"{skipped} touched no code, {len(flagged)} look unnoted")
    return 0


def gate_wired(notes, repo):
    """Detect whether anything runs the verifier. Returns (wired, report).

    Detection is separated from printing so `new-note.py` can refuse to mark a
    note `implemented` in a repository where nothing runs the gate: a note in
    an ungated tree is a note nobody will ever be reminded to read.
    """
    report = []
    wired = True

    if notes.is_dir():
        report.append(f"notes dir: OK ({notes})")
    else:
        report.append(f"notes dir: MISSING ({notes}) -- create it with a one-line "
                      f"README.md so the gate has a tree on a fresh clone")
        wired = False

    QUERY_FLAGS = ("--for-path", "--find", "--dump-anchors",
                   "--check-install", "--audit-commits", "--metrics",
                   "--bound-changes", "--stale", "--suggest")

    def command_runs_verifier(command):
        line = command.strip()
        return bool(line and not line.startswith("#")
                    and "verify-notes" in line and "--notes-dir" in line
                    and not any(flag in line for flag in QUERY_FLAGS))

    def runs_verifier(text):
        """True only for a verifier invocation, not an advisory query.

        GitHub Actions commonly uses `run: |` / `run: >-`; those blocks must be
        evaluated as one command so a wrapped `--suggest` cannot look like a
        bare verifier invocation on its first line.
        """
        lines = text.splitlines()
        i = 0
        while i < len(lines):
            raw = lines[i]
            stripped = raw.strip()
            if re.match(r"run:\s*[|>]", stripped):
                indent = len(raw) - len(raw.lstrip())
                block = []
                i += 1
                while i < len(lines):
                    nxt = lines[i]
                    if nxt.strip() and len(nxt) - len(nxt.lstrip()) <= indent:
                        break
                    block.append(nxt.strip())
                    i += 1
                if command_runs_verifier(" ".join(block)):
                    return True
                continue
            if stripped.endswith("\\"):
                parts = [stripped[:-1]]
                i += 1
                while i < len(lines) and lines[i].rstrip().endswith("\\"):
                    parts.append(lines[i].strip()[:-1])
                    i += 1
                if i < len(lines):
                    parts.append(lines[i].strip())
                if command_runs_verifier(" ".join(parts)):
                    return True
                i += 1
                continue
            if command_runs_verifier(stripped):
                return True
            i += 1
        return False

    hook_ok = False
    # Check the default location plus `.githooks/`, the conventional tracked
    # hooks dir for repos that wire `core.hooksPath`. Query-only invocations
    # are reminders, not the consistency gate.
    for hook in (repo / ".git" / "hooks" / "pre-commit",
                 repo / ".githooks" / "pre-commit"):
        try:
            hook_text = hook.read_text(encoding="utf-8-sig", errors="ignore")
        except OSError:
            continue
        if runs_verifier(hook_text):
            hook_ok = True
    report.append(f"pre-commit hook: {'OK' if hook_ok else 'MISSING'} "
                  f"(.git/hooks or .githooks; query-only invocations do not count)")

    ci_hits = []
    workflows = repo / ".github" / "workflows"
    if workflows.is_dir():
        for wf in sorted(workflows.glob("*.yml")) + sorted(workflows.glob("*.yaml")):
            try:
                text = wf.read_text(encoding="utf-8-sig", errors="ignore")
            except OSError:
                continue
            if runs_verifier(text):
                ci_hits.append(wf.relative_to(repo).as_posix())
    for candidate in (".gitlab-ci.yml", "azure-pipelines.yml"):
        p = repo / candidate
        try:
            if p.is_file() and runs_verifier(p.read_text(
                    encoding="utf-8-sig", errors="ignore")):
                ci_hits.append(candidate)
        except OSError:
            continue
    report.append(f"CI config: {', '.join(ci_hits) if ci_hits else 'NOT FOUND'} "
                  f"(a packaging-script wiring cannot be auto-detected)")

    return wired and (hook_ok or ci_hits), report


def agent_doc_pointer(notes, repo):
    """Repository extension: does an agent-facing doc point at the notes tree?

    The gate can be perfectly wired and still useless when no standing doc tells
    agents the notes exist. Advisory only: a missing pointer is a
    discoverability gap, not a broken gate, so it never changes the verdict.
    """
    try:
        doc_rel = notes.resolve().relative_to(repo.resolve()).as_posix()
    except (OSError, ValueError):
        doc_rel = notes.as_posix()
    for candidate in ("AGENTS.md", "CLAUDE.md", "README.md",
                      "docs/GOAL.md", "docs/HANDOFF.md"):
        try:
            text = (repo / candidate).read_text(
                encoding="utf-8-sig", errors="ignore")
        except OSError:
            continue
        if doc_rel in text or "verify-notes" in text or ".agents/notes" in text:
            return f"agent doc pointer: OK ({candidate} mentions {doc_rel})"
    return (f"agent doc pointer: MISSING — no AGENTS.md/CLAUDE.md/README.md "
            f"(or docs/GOAL.md, docs/HANDOFF.md) mentions `{doc_rel}`; agents "
            f"will never know the notes exist. Add the standing rule plus the "
            f"`--for-path` reverse lookup (see SKILL.md 'Installing into a "
            f"repository'); pointers only, never copied decision content")


def check_install(notes, repo):
    """Read-only wiring self-check: the tree exists and some runner invokes it.

    A packaging/release-script wiring cannot be detected generically, so the
    gate counts a pre-commit hook or a CI config that mentions verify-notes.
    Prints one line per check plus a verdict; returns 0 only when installed.
    """
    wired, report = gate_wired(notes, repo)
    for line in report:
        print(line)
    print(agent_doc_pointer(notes, repo))
    if wired:
        print(f"INSTALLED: {notes} is verified by a pre-commit hook or CI")
        return 0
    print("NOT INSTALLED: wire the gate with a pre-commit hook or a CI job "
          "(see SKILL.md 'Installing into a repository'), then re-run "
          "--check-install")
    return 1


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("--notes-dir", default=os.environ.get("NOTES_DIR", ".agents/notes"))
    ap.add_argument("--repo-root", default=".")
    ap.add_argument("--no-strict", action="store_true")
    ap.add_argument(
        "--allow-missing",
        action="store_true",
        help="treat a missing notes directory as OK (not recommended for CI)",
    )
    ap.add_argument(
        "--seal",
        action="store_true",
        help="record the SHA-256 of every archived note in archived/manifest.json",
    )
    ap.add_argument(
        "--reseal",
        action="store_true",
        help=(
            "rewrite digests that no longer match, printing each one; for tooling "
            "migrations (e.g. a digest-algorithm change), never for editing history"
        ),
    )
    ap.add_argument(
        "--strict-anchors",
        action="store_true",
        help="make a `path::anchor` whose anchor is missing from that file an error",
    )
    ap.add_argument(
        "--retired-prefix",
        action="append",
        default=[],
        metavar="PATH/",
        help=(
            "repo-relative prefix of deliberately deleted code (repeatable); "
            "verification targets under it are kept as history, not required to exist"
        ),
    )
    ap.add_argument(
        "--no-name-heuristic",
        action="store_true",
        help="skip the renamed-test-name warning (it is a language-shaped heuristic)",
    )
    ap.add_argument(
        "--no-bare-resolution",
        action="store_true",
        help="skip resolving backticked bare filenames (avoids the repo walk)",
    )
    ap.add_argument(
        "--find",
        metavar="REGEX",
        help="print notes matching REGEX (title, body, or filename) and exit",
    )
    ap.add_argument(
        "--for-path",
        metavar="PATH",
        nargs="+",
        help="print the notes citing PATH (a file under the cited path, or "
             "the cited path itself), newest first, and exit without verifying",
    )
    ap.add_argument(
        "--limit",
        type=int,
        default=10,
        metavar="N",
        help="with --for-path: list at most N notes (default 10, 0 = all)",
    )
    ap.add_argument(
        "--include-archived",
        action="store_true",
        help="with --for-path: also list archived notes (history, not current locks)",
    )
    ap.add_argument(
        "--dump-anchors",
        action="store_true",
        help="print every `path::anchor` bound in ## Verification, one per "
             "line, for a repo-side check against the real test list, and exit",
    )
    ap.add_argument(
        "--metrics",
        action="store_true",
        help="advisory note-debt report (volume, hot files, duplicate "
             "bindings, bug-fix notes without a test) and exit",
    )
    ap.add_argument(
        "--bound-changes",
        action="store_true",
        help="advisory: list notes whose bound test changed versus --base but "
             "that were not updated in the same diff, then exit",
    )
    ap.add_argument(
        "--stale",
        action="store_true",
        help="friendly alias for --bound-changes; never fails the gate",
    )
    ap.add_argument(
        "--suggest",
        action="store_true",
        help="non-blocking review of test gaps and notes bound to changed tests",
    )
    ap.add_argument(
        "--staged",
        action="store_true",
        help="with --suggest, --stale, or --bound-changes: inspect only staged paths",
    )
    ap.add_argument(
        "--audit-commits",
        metavar="N",
        type=int,
        nargs="?",
        const=100,
        default=None,
        help="advisory scan of the last N commits (default 100, 0 = all): "
             "warn on fix-looking commits that touched code but added "
             "neither a note nor a test file, then exit",
    )
    ap.add_argument(
        "--baseline",
        metavar="FILE",
        default=None,
        help="suppress warnings listed in FILE (JSON {warnings: [...]}, "
             "portable $NOTES/$REPO keys); errors are never baselined",
    )
    ap.add_argument(
        "--update-baseline",
        action="store_true",
        help="write current warnings to --baseline and pass; use once to "
             "adopt the gate incrementally, then keep the file in version control",
    )
    ap.add_argument(
        "--changed-only",
        action="store_true",
        help="limit *warnings* to notes changed versus git <base> "
             "(untracked included); errors always cover the whole tree",
    )
    ap.add_argument(
        "--base",
        default=None,
        help="git ref for --changed-only or --bound-changes (default: HEAD)",
    )
    ap.add_argument(
        "--max-bindings",
        type=int,
        default=0,
        metavar="N",
        help="optional error when more than N live notes bind the same test file "
             "(default 0: advisory only). Use --metrics for the default report",
    )
    ap.add_argument(
        "--check-install",
        action="store_true",
        help="read-only wiring self-check: report whether the notes tree and "
             "a runner (pre-commit hook or CI config) exist, then exit",
    )
    args = ap.parse_args(argv)

    if args.update_baseline and not args.baseline:
        ap.error("--update-baseline requires --baseline FILE")
    if args.update_baseline and args.changed_only:
        ap.error("--update-baseline cannot be combined with --changed-only: "
                 "a baseline written from a partial tree would be incomplete")
    if args.staged and not (args.suggest or args.stale or args.bound_changes):
        ap.error("--staged requires --suggest, --stale, or --bound-changes")
    if args.staged and args.base is not None:
        ap.error("--base cannot be combined with --staged")
    if args.base is not None and not (
            args.changed_only or args.bound_changes or args.stale or args.suggest):
        print("ignoring --base without --changed-only, --bound-changes, --stale, "
              "or --suggest", file=sys.stderr)
    base = args.base or "HEAD"

    notes = Path(args.notes_dir)
    repo = Path(args.repo_root)
    strict = not args.no_strict
    errors, warnings = [], []
    archived = []

    if args.check_install:
        return check_install(notes, repo)

    if not notes.is_dir():
        msg = f"no notes dir at {notes}"
        if args.allow_missing:
            print(f"{msg}, nothing to verify (allow-missing)")
            return 0
        print(f"{msg}", file=sys.stderr)
        return 1

    if args.find:
        return find_notes(notes, args.find)

    if args.for_path:
        return covered_notes(notes, args.for_path, limit=args.limit,
                             include_archived=args.include_archived)

    if args.dump_anchors:
        return dump_anchors(notes)

    if args.metrics:
        return metrics(notes)

    if args.bound_changes or args.stale:
        return bound_changes(notes, repo, base, staged=args.staged)

    if args.suggest:
        return suggest(notes, repo, base, staged=args.staged)

    if args.audit_commits is not None:
        return audit_commits(notes, repo, args.audit_commits)

    if (notes / "INDEX.md").exists():
        errors.append(f"{notes}/INDEX.md: no centralized index, the tree is the index")

    collected, edges = [], []
    bare_index = BareIndex(repo)
    file_cache = {}
    note_names = {p.name for p in notes.rglob("*.md")}

    changed = None
    if args.changed_only:
        changed = get_changed_paths(repo, base)
        if changed is None:
            print("changed-only: git unavailable, checking the full tree",
                  file=sys.stderr)

    def warnings_for_note(md):
        """False only when --changed-only can prove this note is untouched.

        Notes outside the repo tree stay enabled (conservative: never silence
        what git cannot see).
        """
        if changed is None:
            return True
        try:
            resolved = md.resolve()
        except OSError:
            return True
        try:
            resolved.relative_to(repo.resolve())
        except (OSError, ValueError):
            return True
        return resolved in changed
    for top in sorted(p for p in notes.iterdir() if p.name not in SKIP_NAMES):
        if not top.is_dir():
            errors.append(f"{notes}/{top.name}: unexpected file at notes root")
            continue
        if top.name not in LIFECYCLES:
            errors.append(f"{notes}/{top.name}: unknown lifecycle folder")
            continue
        for second in sorted(top.iterdir()):
            if second.name in SKIP_NAMES:
                continue
            if second.is_file():
                errors.append(f"{second}: notes must live at `{top.name}/<class>/yyyy-mm-dd-topic.md`")
                continue
            if second.name not in CLASSES:
                errors.append(f"{second}: unknown class folder (allowed: {', '.join(CLASSES)})")
                continue
            for stray in sorted(second.rglob("*")):
                if stray.is_file() and stray.suffix != ".md" and stray.name not in SKIP_NAMES:
                    errors.append(f"{stray}: only `.md` notes live under `{top.name}/{second.name}/`")
            for md in sorted(second.rglob("*.md")):
                if md.name.endswith(".zh.md"):
                    continue
                rel = md.relative_to(second)
                if len(rel.parts) > 1:
                    errors.append(f"{md}: notes must live directly in `{top.name}/{second.name}/`, no subdirectories")
                    continue
                if not FILENAME_RE.match(md.name):
                    errors.append(f"{md}: filename must be `yyyy-mm-dd-topic.md`")
                    continue
                if top.name == "archived":
                    archived.append((md, md.relative_to(notes).as_posix()))
                e, w, supersedes = check_file(md, top.name, second.name, repo, strict, args,
                                              bare_index, note_names,
                                              file_cache=file_cache)
                errors.extend(e)
                if warnings_for_note(md):
                    warnings.extend(w)
                collected.append((md, top.name, second.name))
                for kind, target in supersedes:
                    edges.append((md.name, kind, target, top.name))

    by_basename = {}
    for md, _lifecycle, _cls in collected:
        by_basename.setdefault(md.name, []).append(md)
    for name in sorted(by_basename):
        if len(by_basename[name]) > 1:
            dupes = ", ".join(str(p) for p in sorted(by_basename[name]))
            errors.append(
                f"{name}: duplicate note filename in {dupes}; basenames are "
                f"the supersede/reference key and must be unique across the tree"
            )

    errors.extend(check_supersede_graph(collected, edges))
    errors.extend(hot_bindings(notes, args.max_bindings))

    manifest = load_manifest(notes)
    if manifest is None:
        errors.append(f"{notes}/archived/{MANIFEST_NAME}: manifest must be a JSON object")
    else:
        if (args.seal or args.reseal) and not errors:
            # `--seal` 是 append-only：只补缺失条目，绝不改写已记录的哈希——
            # 密封后被改过的 note 就该一直红着，修正靠新 note，不靠改历史。
            # `--reseal` 是**工具迁移**的显式出口（例如摘要算法从原始字节改为
            # 行尾归一化）：它改写不一致的摘要并逐条打印路径，改动在评审里可见。
            sealed = []
            for md, rel in archived:
                digest = note_digest(md)
                if rel not in manifest:
                    manifest[rel] = digest
                    sealed.append(("sealed", rel))
                elif args.reseal and not is_retired(manifest[rel]) and manifest[rel] != digest:
                    manifest[rel] = digest
                    sealed.append(("resealed", rel))
            if sealed:
                (notes / "archived" / MANIFEST_NAME).write_text(
                    json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8")
                for action, rel in sealed:
                    print(f"{action} {rel}")
        live = {rel for _, rel in archived}
        for rel in sorted(set(manifest) - live):
            if not is_retired(manifest[rel]):
                errors.append(f"{notes}/{rel}: sealed archived note is missing "
                              f"(retire it deliberately with `new-note.py --retire`)")
        for md, rel in archived:
            if rel not in manifest:
                errors.append(f"{notes}/{rel}: archived note is not sealed (run with --seal)")
            elif is_retired(manifest[rel]):
                errors.append(f"{notes}/{rel}: note was retired on "
                              f"{manifest[rel]['retired']} and has reappeared")
            elif manifest[rel] != note_digest(md):
                errors.append(f"{notes}/{rel}: archived note was modified after sealing")

    if args.baseline or args.update_baseline:
        baseline = load_baseline(args.baseline)
        if baseline is None:
            errors.append(f"{args.baseline}: baseline must be a JSON object "
                          f"{{version: {BASELINE_VERSION}, warnings: [...]}}")
        elif args.update_baseline:
            keys = sorted(warning_key(w, notes, repo) for w in warnings)
            Path(args.baseline).write_text(
                json.dumps({"version": BASELINE_VERSION, "warnings": keys},
                           indent=2, sort_keys=True) + "\n", encoding="utf-8")
            print(f"wrote {len(keys)} warning(s) to baseline {args.baseline}")
            warnings = []
        else:
            kept = [w for w in warnings
                    if warning_key(w, notes, repo) not in baseline]
            suppressed = len(warnings) - len(kept)
            if suppressed:
                print(f"suppressed {suppressed} known warning(s) via baseline "
                      f"{args.baseline}")
            warnings = kept

    for w in warnings:
        print(w)
    if errors:
        print(f"\n{len(errors)} error(s):")
        for e in errors:
            print(f"  {e}")
        return 1
    print(f"OK: regression notes under {notes} verified")
    return 0


if __name__ == "__main__":
    sys.exit(main())
