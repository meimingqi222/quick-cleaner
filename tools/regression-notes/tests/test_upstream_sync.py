"""Behaviour added when the vendored verifier was synced to upstream 0.9.0.

The vendored copy is a fork: upstream's `spec-change` class, the advisory
`--suggest` / `--stale` reports, the new `--for-path` output shape and the
all-section `path::anchor` check arrive here, but `--retired-prefix` and the
vendored blocking contract (`## Verification` is the only hard test contract)
must survive every sync.

Run: `python -X utf8 -m unittest discover -s tools/regression-notes/tests`
"""

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

TOOL = Path(__file__).resolve().parent.parent / "verify-notes.py"

NOTE = """# Agent Note: {title}

Status: implemented

## Problem

{problem}

## Decision

{decision}

## Alternatives considered

Fixture alternatives.

## Consequences

{consequences}
"""

TODAY = "2026-09-01"


class SyncCase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        (self.root / "tests").mkdir()
        (self.root / "tests" / "test_login.py").write_text(
            "def test_login():\n    pass\n", encoding="utf-8")
        self.notes = self.root / "notes"

    def tearDown(self):
        self._tmp.cleanup()

    def write_note(self, lifecycle, cls, body, name=f"{TODAY}-fixture-decision.md"):
        path = self.notes / lifecycle / cls / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body, encoding="utf-8")
        return path

    def run_tool(self, *extra):
        return subprocess.run(
            [sys.executable, str(TOOL), "--notes-dir", str(self.notes),
             "--repo-root", str(self.root), *extra],
            capture_output=True, text=True)

    def git(self, *args):
        subprocess.run(
            ["git", "-C", str(self.root), "-c", "user.name=fixture",
             "-c", "user.email=fixture@example.invalid", *args],
            check=True, capture_output=True, text=True)


class TestSpecChangeClass(SyncCase):
    def test_spec_change_class_is_accepted(self):
        """Upstream 0.9.0 added `spec-change` for a deliberately changed
        requirement; before the sync the verifier rejected the folder."""
        self.write_note(
            "implemented", "spec-change",
            NOTE.format(title="Deliberate requirement change",
                        problem="The old requirement was replaced on purpose.",
                        decision="The new requirement is the contract now.",
                        consequences="Nothing depends on the old wording."))
        result = self.run_tool()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_unknown_class_is_still_rejected(self):
        self.write_note(
            "implemented", "not-a-class",
            NOTE.format(title="Unknown class",
                        problem="Fixture problem.",
                        decision="Fixture decision.",
                        consequences="Fixture consequences."))
        result = self.run_tool()
        self.assertNotEqual(result.returncode, 0, result.stdout)


class TestAdvisoryReports(SyncCase):
    def test_suggest_and_stale_run_and_exit_zero_on_clean_tree(self):
        """The CI/pre-commit advisory steps must never fail the gate."""
        self.write_note(
            "implemented", "testing",
            NOTE.format(title="Clean tree",
                        problem="Fixture problem.",
                        decision="Covered by `tests/test_login.py`.",
                        consequences="Fixture consequences."))
        self.git("init", "-q")
        self.git("add", "-A")
        self.git("commit", "-qm", "fixture")

        suggest = self.run_tool("--suggest", "--base", "HEAD")
        self.assertEqual(suggest.returncode, 0, suggest.stdout + suggest.stderr)
        self.assertIn("no changes versus HEAD", suggest.stdout)

        stale = self.run_tool("--stale", "--base", "HEAD")
        self.assertEqual(stale.returncode, 0, stale.stdout + stale.stderr)
        self.assertIn("no changed test file versus HEAD", stale.stdout)

    def test_staged_variants_run_and_exit_zero(self):
        self.write_note(
            "implemented", "testing",
            NOTE.format(title="Staged tree",
                        problem="Fixture problem.",
                        decision="Covered by `tests/test_login.py`.",
                        consequences="Fixture consequences."))
        self.git("init", "-q")
        self.git("add", "-A")
        self.git("commit", "-qm", "fixture")

        for flag in ("--suggest", "--stale"):
            result = self.run_tool(flag, "--staged")
            self.assertEqual(result.returncode, 0, flag + result.stdout + result.stderr)


class TestForPathFormat(SyncCase):
    def test_for_path_lists_title_and_decision_in_new_shape(self):
        """The pre-commit hook parses this output; it must keep one entry per
        note (title plus decision) and a countable summary line."""
        self.write_note(
            "implemented", "testing",
            NOTE.format(title="Login retry contract",
                        problem="Fixture problem.",
                        decision="Covered by `tests/test_login.py`.",
                        consequences="Fixture consequences."))
        result = self.run_tool("--for-path", "tests/test_login.py")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("[locks] implemented/testing/", result.stdout)
        self.assertIn("Login retry contract", result.stdout)
        self.assertIn("1 note(s) cite 1 queried path(s)", result.stdout)


class TestRetiredPrefixComposition(SyncCase):
    def test_retired_binding_outside_verification_stays_history(self):
        """`--retired-prefix` must also silence the new all-section binding
        check, not just the bug-fix `## Verification` one."""
        self.write_note(
            "implemented", "architecture",
            NOTE.format(title="Retired reference implementation",
                        problem="Fixture problem.",
                        decision="Fixture decision.",
                        consequences="- `src/core/cleaner.rs::old_rust_test`"))
        without = self.run_tool()
        self.assertIn("binding target not found", without.stdout)
        with_flag = self.run_tool("--retired-prefix", "src/")
        self.assertEqual(with_flag.returncode, 0,
                         with_flag.stdout + with_flag.stderr)
        self.assertNotIn("binding target not found", with_flag.stdout)

    def test_live_binding_outside_verification_is_still_reported(self):
        """Only retired prefixes are exempt: a live Go binding that resolves
        nowhere keeps being reported (the vendored contract downgrades it to a
        warning outside `## Verification`, but never drops it)."""
        self.write_note(
            "implemented", "architecture",
            NOTE.format(title="Live binding",
                        problem="Fixture problem.",
                        decision="Fixture decision.",
                        consequences="- `internal/core/gone_test.go::TestGone`"))
        result = self.run_tool("--retired-prefix", "src/")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("internal/core/gone_test.go::TestGone", result.stdout)


if __name__ == "__main__":
    unittest.main()
