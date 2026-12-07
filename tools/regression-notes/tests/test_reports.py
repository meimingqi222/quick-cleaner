"""Advisory reports: commit audit, note-debt metrics, and bound-test changes."""

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SKILL_DIR = Path(__file__).resolve().parent.parent
VERIFY = SKILL_DIR / "scripts" / "verify-notes.py"

NOTE = """# Agent Note: Retry once

Status: implemented

## Problem

Retries overlap.

## Decision

Serialize retries behind a latch.

## Alternatives considered

**Unbounded retries.** Still races.

## Consequences

One in-flight retry.

## Verification

- `tests/test_a.py::test_retry`

Proved: the pre-fix run failed at the latch assertion.
"""

NO_TEST_NOTE = """# Agent Note: Preserve the parser

Status: implemented

## Problem

The parser dropped a field.

## Decision

Keep the field.

## Alternatives considered

**Drop it.** Loses data.

## Consequences

More memory.

## Verification

- `src/parser.py`

Proved: the pre-fix run failed at the field assertion.
"""


def run(*args, cwd):
    return subprocess.run([sys.executable, str(VERIFY), *args], cwd=cwd,
                          capture_output=True, text=True, encoding="utf-8")


def git(repo, *args):
    return subprocess.run(
        ["git", "-c", "user.email=test@example.com",
         "-c", "user.name=Test", *args],
        cwd=repo, capture_output=True, text=True, encoding="utf-8")


class Repo:
    def __init__(self, tmp):
        self.root = Path(tmp)
        (self.root / "src").mkdir()
        (self.root / "tests").mkdir()
        (self.root / ".agents" / "notes").mkdir(parents=True)
        (self.root / ".agents" / "notes" / "README.md").write_text(
            "Regression notes.\n", encoding="utf-8")
        (self.root / "src" / "a.py").write_text("x = 1\n", encoding="utf-8")
        (self.root / "tests" / "test_a.py").write_text(
            "def test_retry():\n    assert True\n", encoding="utf-8")
        git(self.root, "init", "-q")
        self.commit("chore: scaffold")

    def commit(self, message):
        git(self.root, "add", "-A")
        r = git(self.root, "commit", "-qm", message)
        if r.returncode != 0:
            raise AssertionError(r.stderr)

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        return path


class TestAuditCommits(unittest.TestCase):
    def test_fix_with_a_test_is_not_flagged(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write("src/a.py", "x = 2\n")
            repo.write("tests/test_a.py", "def test_retry():\n    assert 2\n")
            repo.commit("fix: retry latch")
            r = run("--notes-dir", ".agents/notes", "--audit-commits", "5",
                    cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertNotIn("WARNING", r.stdout)
            self.assertIn("1 carried a test", r.stdout)

    def test_fix_without_a_test_or_note_is_flagged(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write("src/a.py", "x = 2\n")
            repo.commit("fix: retry latch")
            r = run("--notes-dir", ".agents/notes", "--audit-commits", "5",
                    cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("WARNING", r.stdout)
            self.assertIn("no note and no test file", r.stdout)

    def test_fix_that_updates_a_note_is_not_flagged(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md",
                       NOTE)
            repo.write("src/a.py", "x = 2\n")
            repo.commit("fix: retry latch")
            r = run("--notes-dir", ".agents/notes", "--audit-commits", "5",
                    cwd=repo.root)
            self.assertNotIn("WARNING", r.stdout)
            self.assertIn("1 carried a note", r.stdout)


class TestMetrics(unittest.TestCase):
    def test_spaced_bindings_survive_reports_and_reverse_lookup(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            anchor = "keeps cache / 思考 separate"
            binding = f"tests/test_a.py::{anchor}"
            repo.write("tests/test_a.py", f'# {anchor}\n')
            note = ".agents/notes/implemented/bug-fix/2026-01-02-one.md"
            repo.write(note, NOTE.replace("tests/test_a.py::test_retry", binding))
            repo.commit("fix: preserve spaced bindings")
            metrics = run("--notes-dir", ".agents/notes", "--metrics", cwd=repo.root)
            self.assertEqual(metrics.returncode, 0, metrics.stderr)
            self.assertIn("bug-fix notes without a tests/ path: 0", metrics.stdout)
            dumped = run("--notes-dir", ".agents/notes", "--dump-anchors", cwd=repo.root)
            self.assertEqual(dumped.returncode, 0, dumped.stderr)
            self.assertIn(binding, dumped.stdout)
            lookup = run("--notes-dir", ".agents/notes", "--for-path", "tests/test_a.py",
                         cwd=repo.root)
            self.assertIn("2026-01-02-one.md", lookup.stdout)
            repo.write("tests/test_a.py", f'# {anchor}\n# unrelated test added\n')
            changed = run("--notes-dir", ".agents/notes", "--bound-changes", cwd=repo.root)
            self.assertEqual(changed.returncode, 0, changed.stderr)
            self.assertIn("2026-01-02-one.md", changed.stdout)
            self.assertIn("review", changed.stdout)

    def test_reports_hot_files_and_unbound_bug_fixes(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-02-one.md",
                       NOTE)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-03-two.md",
                       NOTE)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-04-no-test.md",
                       NO_TEST_NOTE)
            repo.write(".agents/notes/implemented/spec-change/2026-01-05-spec.md",
                       NO_TEST_NOTE)
            repo.write(".agents/notes/archived/bug-fix/2026-01-06-old.md",
                       NOTE.replace("Status: implemented",
                                    "Status: implemented\nArchived: 2026-01-06\n"
                                    "Superseded-by: 2026-01-02-one.md"))
            r = run("--notes-dir", ".agents/notes", "--metrics",
                    cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("notes: 5 (archived 1, implemented 4)", r.stdout)
            self.assertIn("spec-change 1", r.stdout)
            self.assertIn("test files cited by more than one note: 1", r.stdout)
            self.assertIn("2  tests/test_a.py", r.stdout)
            self.assertIn("bug-fix notes without a tests/ path: 1", r.stdout)


class TestSuggestAndStale(unittest.TestCase):
    def test_suggest_reports_code_change_without_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write("src/a.py", "x = 2\n")
            r = run("--notes-dir", ".agents/notes", "--suggest", cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("code changed without a test file", r.stdout)

    def test_suggest_reviews_unchanged_note_bound_to_changed_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md", NOTE)
            repo.commit("feat: initial")
            repo.write("tests/test_a.py", "def test_retry():\n    assert False\n")
            suggested = run("--notes-dir", ".agents/notes", "--suggest", cwd=repo.root)
            self.assertEqual(suggested.returncode, 0, suggested.stderr)
            self.assertIn("REVIEW", suggested.stdout)
            self.assertIn("2026-01-01-retry.md", suggested.stdout)
            stale = run("--notes-dir", ".agents/notes", "--stale", cwd=repo.root)
            self.assertEqual(stale.returncode, 0, stale.stderr)
            self.assertIn("2026-01-01-retry.md", stale.stdout)

    def test_suggest_is_silent_for_docs_only_changes(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write("docs/readme.md", "Docs only.\n")
            r = run("--notes-dir", ".agents/notes", "--suggest", cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("documentation/notes-only", r.stdout)

    def test_staged_suggest_ignores_unstaged_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write("src/a.py", "x = 2\n")
            git(repo.root, "add", "src/a.py")
            repo.write("tests/test_a.py", "def test_retry():\n    assert False\n")
            staged = run("--notes-dir", ".agents/notes", "--suggest", "--staged",
                         cwd=repo.root)
            self.assertEqual(staged.returncode, 0, staged.stderr)
            self.assertIn("code changed without a test file", staged.stdout)
            whole_tree = run("--notes-dir", ".agents/notes", "--suggest",
                             cwd=repo.root)
            self.assertIn("code and tests changed", whole_tree.stdout)

    def test_staged_stale_ignores_unstaged_test(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md", NOTE)
            repo.commit("feat: initial")
            repo.write("src/a.py", "x = 2\n")
            git(repo.root, "add", "src/a.py")
            repo.write("tests/test_a.py", "def test_retry():\n    assert False\n")
            staged = run("--notes-dir", ".agents/notes", "--stale", "--staged",
                         cwd=repo.root)
            self.assertEqual(staged.returncode, 0, staged.stderr)
            self.assertIn("no changed test file", staged.stdout)
            whole_tree = run("--notes-dir", ".agents/notes", "--stale",
                             cwd=repo.root)
            self.assertIn("2026-01-01-retry.md", whole_tree.stdout)

    def test_staged_requires_a_query_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            r = run("--notes-dir", ".agents/notes", "--staged", cwd=repo.root)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("--staged requires", r.stderr)

    def test_staged_rejects_base(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            r = run("--notes-dir", ".agents/notes", "--suggest", "--staged",
                    "--base", "HEAD", cwd=repo.root)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("--base cannot be combined with --staged", r.stderr)


class TestBoundChanges(unittest.TestCase):
    def test_warns_when_a_bound_test_changes_without_the_note(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md",
                       NOTE)
            repo.commit("feat: initial")
            repo.write("tests/test_a.py",
                       "def test_retry():\n    assert False\n")
            r = run("--notes-dir", ".agents/notes", "--bound-changes",
                    cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("WARNING", r.stdout)
            self.assertIn("2026-01-01-retry.md", r.stdout)
            self.assertIn("1 note(s) bind changed test(s)", r.stdout)

    def test_updating_the_note_in_the_same_diff_is_silent(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Repo(tmp)
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md",
                       NOTE)
            repo.commit("feat: initial")
            repo.write("tests/test_a.py",
                       "def test_retry():\n    assert False\n")
            repo.write(".agents/notes/implemented/bug-fix/2026-01-01-retry.md",
                       NOTE.replace("Serialize retries", "Serialize retries carefully"))
            r = run("--notes-dir", ".agents/notes", "--bound-changes",
                    cwd=repo.root)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertNotIn("WARNING", r.stdout)
            self.assertIn("0 note(s) bind changed test(s)", r.stdout)


if __name__ == "__main__":
    unittest.main()
