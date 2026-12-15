import contextlib
import importlib.util
import io
import subprocess
import sys
import tempfile
import types
import unittest
from datetime import date
from pathlib import Path

SKILL_DIR = Path(__file__).resolve().parent.parent


def _load_script(name, filename):
    spec = importlib.util.spec_from_file_location(name, SKILL_DIR / "scripts" / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


_VERIFIER_MOD = _load_script("verify_notes_inproc", "verify-notes.py")
_NEW_NOTE_MOD = _load_script("new_note_inproc", "new-note.py")


def _run_inproc(mod, argv):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        try:
            rc = mod.main(list(argv))
            if rc is None:
                rc = 0
        except SystemExit as exc:
            rc = exc.code if isinstance(exc.code, int) else (1 if exc.code else 0)
    return types.SimpleNamespace(returncode=rc, stdout=out.getvalue(), stderr=err.getvalue())


def _run_cli(cmd, **kwargs):
    if len(cmd) >= 2 and cmd[0] == sys.executable:
        script = Path(cmd[1]).name
        if script == "verify-notes.py":
            return _run_inproc(_VERIFIER_MOD, cmd[2:])
        if script == "new-note.py":
            return _run_inproc(_NEW_NOTE_MOD, cmd[2:])
    return subprocess.run(cmd, **kwargs)

GOOD = """# Agent Note: Fix login retry race

Status: implemented

## Problem

Retries overlap and double-submit.

## Decision

Serialize retries behind a latch.

## Alternatives considered

**Unbounded retries.** Wastes quota and still races.

## Consequences

One in-flight retry at a time.

## Verification

Covered by `tests/test_login.py`.

Proved: temporarily disabled the latch → the test above failed as expected, then reverted.
"""

ARCHIVED_GOOD = GOOD.replace(
    "Status: implemented",
    f"Status: implemented\nArchived: {date.today():%Y-%m-%d}",
)


def write_tree(root, notes):
    for rel, content in notes.items():
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")


class TestVerifyNotes(unittest.TestCase):
    def test_other_commands_use_subprocess(self):
        result = _run_cli([sys.executable, "-c", "print('child')"],
                          capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout.strip(), "child")

    def run_verifier(self, files, extra=None, repo_files=("tests/test_login.py",)):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for f in repo_files:
                p = root / f
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, files)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)] + (extra or []),
                capture_output=True, text=True)
            return r

    def test_good_note_passes(self):
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_missing_alternatives_passes(self):
        bad = GOOD.replace("## Alternatives considered", "## Notes")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_status_mismatch_fails(self):
        bad = GOOD.replace("Status: implemented", "Status: proposed")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("Status:", r.stdout)

    def test_missing_verification_target_fails(self):
        bad = GOOD.replace("tests/test_login.py", "tests/test_missing.py")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("not found", r.stdout)

    def test_missing_verification_target_warns_with_no_strict(self):
        bad = GOOD.replace("tests/test_login.py", "tests/test_missing.py")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad},
                              extra=["--no-strict"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("WARNING", r.stdout)

    def test_missing_proved_line_warns_but_passes(self):
        bad = GOOD.replace(
            "Proved: temporarily disabled the latch → the test above failed as expected, then reverted.\n",
            "")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("Proved", r.stdout)

    def test_missing_notes_dir_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            r = subprocess.run(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(root / "nonexistent"), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)

    def test_missing_notes_dir_allow_missing_passes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(root / "nonexistent"), "--allow-missing"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("allow-missing", r.stdout)

    def test_nested_note_fails(self):
        r = self.run_verifier({"implemented/bug-fix/sub/2026-09-08-login-retry-race.md": GOOD})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("no subdirectories", r.stdout)

    def test_new_note_proposed_passes_verifier(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "login-retry-race", "--status", "proposed",
                 "--test", "tests/test_login.py",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_new_note_generic_template_keeps_explicit_tests(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "cache-policy", "--class", "architecture", "--status", "proposed",
                 "--test", "tests/test_cache.py::test_policy",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            created = next(notes.rglob("*cache-policy.md")).read_text(encoding="utf-8")
            self.assertIn("## Verification", created)
            self.assertIn("- `tests/test_cache.py::test_policy`", created)

    def test_new_note_rejected_passes_verifier(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "login-retry-race", "--status", "rejected",
                 "--reason", "duplicates the existing retry policy",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_new_note_rejected_requires_reason(self):
        with tempfile.TemporaryDirectory() as tmp:
            notes = Path(tmp) / "notes"
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "login-retry-race", "--status", "rejected",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("reason", r.stderr.lower())

    def test_new_note_scaffolds_every_class(self):
        """Every class in the verifier's closed set scaffolds and verifies. A
        `proposed` scaffold is used because an `implemented` bug-fix deliberately
        fails until its `Proved:` placeholder is replaced."""
        import importlib.util
        spec = importlib.util.spec_from_file_location(
            "verify_notes", SKILL_DIR / "scripts" / "verify-notes.py")
        verifier = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(verifier)
        for cls in verifier.CLASSES:
            with self.subTest(cls=cls):
                with tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    (root / "tests").mkdir()
                    (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
                    notes = root / "notes"
                    r = _run_cli(
                        [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                         "some-topic", "--class", cls, "--status", "proposed",
                         "--notes-dir", str(notes)],
                        capture_output=True, text=True)
                    self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
                    r = _run_cli(
                        [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                         "--notes-dir", str(notes), "--repo-root", str(root)],
                        capture_output=True, text=True)
                    self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_new_note_rejects_unknown_class(self):
        with tempfile.TemporaryDirectory() as tmp:
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "some-idea", "--class", "not-a-class",
                 "--notes-dir", str(Path(tmp) / "notes")],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("invalid choice", r.stderr)

    def test_new_note_partly_supersedes_adds_section_and_pointer(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {"implemented/bug-fix/2026-09-01-old-decision.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "new-decision", "--class", "bug-fix", "--status", "implemented",
                 "--partly-supersedes", "2026-09-01-old-decision.md",
                 "--allow-ungated", "test scaffold: the gate is not under test here",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            created = notes / "implemented" / "bug-fix" / f"{date.today():%Y-%m-%d}-new-decision.md"
            body = created.read_text(encoding="utf-8")
            self.assertIn("Partly-superseded-by: 2026-09-01-old-decision.md", body)
            self.assertIn("## Superseded", body)

    def test_new_note_supersedes_requires_archived_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "new-decision", "--status", "implemented",
                 "--supersedes", "2026-09-01-old-decision.md",
                 "--notes-dir", str(Path(tmp) / "notes")],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("archived", r.stderr)

    def test_new_note_archived_with_supersedes_emits_one_header_line_each(self):
        """The archived and supersede lines must each appear exactly once, and the
        scaffold must verify once sealed."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {"implemented/bug-fix/2026-09-01-old-decision.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "new-decision", "--class", "bug-fix", "--status", "archived",
                 "--supersedes", "2026-09-01-old-decision.md",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            created = notes / "archived" / "bug-fix" / f"{date.today():%Y-%m-%d}-new-decision.md"
            body = created.read_text(encoding="utf-8")
            self.assertEqual(body.count("Archived: "), 1, body[:200])
            self.assertEqual(body.count("Superseded-by: "), 1, body[:200])

            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root), "--seal"],
                capture_output=True, text=True)
            # The scaffold still names a placeholder test target; the header
            # lines themselves must remain singular.
            self.assertIn("verification target(s) not found", r.stdout)
            self.assertNotIn("must be blank", r.stdout)

    def test_new_note_supersedes_and_partly_are_exclusive(self):
        with tempfile.TemporaryDirectory() as tmp:
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "new-decision", "--partly-supersedes", "a.md", "--supersedes", "b.md",
                 "--status", "archived", "--notes-dir", str(Path(tmp) / "notes")],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("mutually exclusive", r.stderr)

    def test_snapshot_style_lock_passes(self):
        good = GOOD.replace("tests/test_login.py", "snapshots/session/login-retry/session.jsonl")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good},
                              repo_files=("snapshots/session/login-retry/session.jsonl",))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_command_not_path_passes(self):
        good = GOOD.replace("Covered by `tests/test_login.py`.",
                            "Covered by `tests/test_login.py`; run via `pnpm run test:e2e`.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_archived_note_passes_when_sealed(self):
        r = self.run_verifier({"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD},
                              extra=["--seal"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        # Each sealed entry is named, so a re-seal in review shows exactly what moved.
        self.assertIn("sealed archived/bug-fix/2026-09-01-login-retry-race.md", r.stdout)

    def test_unsealed_archived_note_fails(self):
        r = self.run_verifier({"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("not sealed", r.stdout)

    def test_archived_note_missing_date_fails(self):
        r = self.run_verifier({"archived/bug-fix/2026-09-01-login-retry-race.md": GOOD})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("Archived", r.stdout)

    def test_archived_date_before_filename_fails(self):
        archived = GOOD.replace(
            "Status: implemented",
            "Status: implemented\nArchived: 2026-08-01"
        )
        r = self.run_verifier({"archived/bug-fix/2026-09-08-login-retry-race.md": archived})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("archived date", r.stdout)

    def test_simplification_class_note_passes(self):
        simple = """# Agent Note: Remove hand-rolled retry queue

Status: implemented

## Problem

The codebase maintains a custom bounded queue that duplicates the vendored one.

## Decision

Use the vendored `Queue` with the existing timeout adapter.

## Alternatives considered

**Keep the custom queue.** It carries extra tests and no upstream maintenance.

## Consequences

Less owned code; the vendored queue's contract now owns timeout behavior.
"""
        r = self.run_verifier({"implemented/simplification/2026-09-01-remove-hand-rolled-queue.md": simple},
                              repo_files=())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_invalid_filename_date_fails(self):
        r = self.run_verifier({"implemented/bug-fix/2026-13-99-login-retry-race.md": GOOD})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("filename date", r.stdout)

    def test_rejected_note_passes(self):
        rejected = """# Agent Note: Retry with exponential backoff

Status: rejected — duplicates the existing retry policy

## Problem

Retries overlap and double-submit.

## Proposal

Add exponential backoff to the login retry path.

## Alternatives considered

**Use the existing retry policy.** The shared policy already handles backoff and jitter; a per-path duplicate would drift.

## Acceptance criteria

<Observable state that means done.>

## Risks

<What could go wrong, and what the change gives up.>
"""
        r = self.run_verifier({"rejected/bug-fix/2026-09-01-retry-backoff.md": rejected},
                              repo_files=())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_rejected_note_missing_reason_fails(self):
        rejected = """# Agent Note: Retry with exponential backoff

Status: rejected —

## Problem

Retries overlap and double-submit.

## Proposal

Add exponential backoff to the login retry path.

## Alternatives considered

**Use the existing retry policy.** The shared policy already handles backoff and jitter.
"""
        r = self.run_verifier({"rejected/bug-fix/2026-09-01-retry-backoff.md": rejected},
                              repo_files=())
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("Status:", r.stdout)

    def test_short_note_fails_cleanly(self):
        r = self.run_verifier({"implemented/bug-fix/2026-09-01-login-retry-race.md":
                               "# Agent Note: x\nStatus: implemented\n"})
        self.assertNotEqual(r.returncode, 0)
        self.assertNotIn("Traceback", r.stderr)

    def test_short_archived_note_fails_cleanly(self):
        short = "# Agent Note: x\n\nStatus: implemented\n"
        r = self.run_verifier({"archived/bug-fix/2026-09-01-login-retry-race.md": short},
                              repo_files=())
        self.assertNotEqual(r.returncode, 0)
        self.assertNotIn("Traceback", r.stderr)

    def test_stray_non_markdown_file_fails(self):
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-01-login-retry-race.md": GOOD,
            "implemented/bug-fix/stray.txt": "x",
        })
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("only `.md`", r.stdout)

    def test_template_placeholder_proved_fails(self):
        bad = GOOD.replace(
            "Proved: temporarily disabled the latch → the test above failed as expected, then reverted.",
            "Proved: <what you re-broke> → the test above failed as expected, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("placeholder", r.stdout)

    def test_new_note_rejects_empty_slug(self):
        with tempfile.TemporaryDirectory() as tmp:
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "登录重试", "--notes-dir", str(Path(tmp) / "notes")],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("slug", r.stderr.lower())

    def test_seal_roundtrip_and_tamper(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD})

            def run(*extra):
                return _run_cli(
                    [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                     "--notes-dir", str(notes), "--repo-root", str(root), *extra],
                    capture_output=True, text=True)

            unsealed = run()
            self.assertNotEqual(unsealed.returncode, 0)
            self.assertIn("not sealed", unsealed.stdout)

            sealed = run("--seal")
            self.assertEqual(sealed.returncode, 0, sealed.stdout + sealed.stderr)
            manifest = notes / "archived" / "manifest.json"
            self.assertTrue(manifest.exists())
            before = manifest.read_bytes()
            self.assertEqual(run().returncode, 0)

            note = notes / "archived" / "bug-fix" / "2026-09-01-login-retry-race.md"
            note.write_text(ARCHIVED_GOOD + "\nTampered.", encoding="utf-8")
            tampered = run()
            self.assertNotEqual(tampered.returncode, 0)
            self.assertIn("modified", tampered.stdout)
            self.assertEqual(manifest.read_bytes(), before)
            self.assertNotEqual(run("--seal").returncode, 0)
            self.assertEqual(manifest.read_bytes(), before)

    def test_sealed_note_deletion_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD})
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            run = lambda *extra: _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root), *extra],
                capture_output=True, text=True)
            self.assertEqual(run("--seal").returncode, 0)
            (notes / "archived" / "bug-fix" / "2026-09-01-login-retry-race.md").unlink()
            r = run()
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("missing", r.stdout)

    def test_malformed_manifest_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD})
            (notes / "archived" / "manifest.json").write_text("not json", encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("manifest", r.stdout)


class TestBindingChecks(unittest.TestCase):
    """`path::anchor` binding, and the two heuristic warnings."""

    def run_verifier(self, files, extra=None, repo_files=("tests/test_login.py",)):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for f in repo_files:
                p = root / f
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, files)
            return _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)] + (extra or []),
                capture_output=True, text=True)

    def note_with_verification(self, verification):
        return GOOD.replace(
            "Covered by `tests/test_login.py`.\n\n"
            "Proved: temporarily disabled the latch → the test above failed as expected, then reverted.",
            verification)

    def test_anchor_present_passes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text(
                "def test_retry_after_lockout():\n    pass\n", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {"implemented/bug-fix/2026-09-08-login-retry-race.md":
                               self.note_with_verification(
                                   "Bound to `tests/test_login.py::test_retry_after_lockout`.\n\n"
                                   "Proved: disabled the latch → that test failed, then reverted.")})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--strict-anchors"], capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_anchor_absent_warns(self):
        bad = self.note_with_verification(
            "Bound to `tests/test_login.py::test_renamed_away`.\n\n"
            "Proved: disabled the latch → that test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("anchor", r.stdout)
        self.assertIn("test_renamed_away", r.stdout)

    def test_spaced_anchors_are_checked_instead_of_silently_skipped(self):
        for anchor, present in [("keeps cache / 思考 separate", True),
                                ("rejects stale totals", False)]:
            with self.subTest(anchor=anchor), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / "tests").mkdir()
                (root / "tests/login.test.ts").write_text(
                    'test("keeps cache / 思考 separate", () => {})\n', encoding="utf-8")
                notes = root / "notes"
                write_tree(notes, {"implemented/bug-fix/2026-09-08-login-retry-race.md":
                                   self.note_with_verification(
                                       f"Bound to `tests/login.test.ts::{anchor}`.\n\n"
                                       "Command example: `python tests/not-a-binding.py`.\n\n"
                                       "Proved: pre-fix assertion expected 60, received 0; fixed run passed.")})
                r = _run_cli(
                    [sys.executable, str(SKILL_DIR / "scripts/verify-notes.py"),
                     "--notes-dir", str(notes), "--repo-root", str(root),
                     "--strict-anchors"], capture_output=True, text=True, encoding="utf-8")
                if present:
                    self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
                else:
                    self.assertNotEqual(r.returncode, 0)
                    self.assertIn(f"anchor `{anchor}` not found", r.stdout)

    def test_anchor_absent_is_error_with_strict_anchors(self):
        bad = self.note_with_verification(
            "Bound to `tests/test_login.py::test_renamed_away`.\n\n"
            "Proved: disabled the latch → that test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": bad},
                              extra=["--strict-anchors"])
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("anchor", r.stdout)

    def test_cpp_scope_operator_is_not_an_anchor(self):
        """`std::filesystem` has no `std` file, so the token stays a plain path
        token and the anchor check never sees it."""
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`; the failure is in `std::filesystem::path`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("anchor", r.stdout)

    def test_dotted_api_member_is_not_a_bare_file(self):
        """`Polygon.area` must not be reported: `area` is not a source extension."""
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`; cross-checked via `Polygon.area` and `obj.value`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("bare filename", r.stdout)

    def test_dotted_class_name_is_not_a_bare_file(self):
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`; see `CheckTool.Engine.Tests` and `R01.G.01`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("bare filename", r.stdout)

    def test_unresolvable_bare_source_file_warns(self):
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`, renamed from `OldLoginTests.cs`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("OldLoginTests.cs", r.stdout)

    def test_bare_resolution_can_be_disabled(self):
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`, renamed from `OldLoginTests.cs`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good},
                              extra=["--no-bare-resolution"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("OldLoginTests.cs", r.stdout)

    def test_stale_test_name_warns(self):
        good = self.note_with_verification(
            "`tests/test_login.py` — `test_retry_after_lockout`.\n\n"
            "Proved: disabled the latch → that test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("test_retry_after_lockout", r.stdout)

    def test_present_test_name_does_not_warn(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text(
                "def test_retry_after_lockout():\n    pass\n", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {"implemented/bug-fix/2026-09-08-login-retry-race.md":
                               self.note_with_verification(
                                   "`tests/test_login.py` — `test_retry_after_lockout`.\n\n"
                                   "Proved: disabled the latch → that test failed, then reverted.")})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertNotIn("test_retry_after_lockout", r.stdout)

    def test_lowercase_prose_identifier_does_not_warn(self):
        """`read_only` / `or_default` are prose, not test names."""
        good = self.note_with_verification(
            "Covered by `tests/test_login.py`; the guard is `read_only` and `or_default`.\n\n"
            "Proved: disabled the latch → the test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("read_only", r.stdout)

    def test_name_heuristic_can_be_disabled(self):
        good = self.note_with_verification(
            "`tests/test_login.py` — `test_retry_after_lockout`.\n\n"
            "Proved: disabled the latch → that test failed, then reverted.")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good},
                              extra=["--no-name-heuristic"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("test_retry_after_lockout", r.stdout)

    def test_dangling_note_reference_warns(self):
        good = GOOD + "\nSee `2026-09-01-renamed-away.md` for the earlier decision.\n"
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("2026-09-01-renamed-away.md", r.stdout)

    def test_resolving_note_reference_does_not_warn(self):
        good = GOOD + "\nSee `2026-09-01-login-retry-race.md` for the earlier decision.\n"
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": good,
            "implemented/bug-fix/2026-09-01-login-retry-race.md": GOOD,
        })
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("2026-09-01-login-retry-race.md", r.stdout)


class TestSupersedeChain(unittest.TestCase):
    """`Superseded-by` / `Partly-superseded-by` header lines."""

    def run_verifier(self, files, extra=None):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, files)
            return _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)] + (extra or []),
                capture_output=True, text=True)

    @staticmethod
    def with_header(note, line):
        return note.replace("Status: implemented", f"Status: implemented\n{line}", 1)

    def test_partly_superseded_with_section_passes(self):
        note = self.with_header(
            GOOD, "Partly-superseded-by: 2026-09-09-login-retry-race.md").replace(
            "## Verification", "## Superseded\n\nThe retry cap no longer applies.\n\n## Verification")
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": note,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": GOOD,
        })
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_partly_superseded_without_section_fails(self):
        note = self.with_header(GOOD, "Partly-superseded-by: 2026-09-09-login-retry-race.md")
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": note,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": GOOD,
        })
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("Superseded", r.stdout)

    def test_unresolvable_supersede_target_fails(self):
        note = self.with_header(
            GOOD, "Partly-superseded-by: 2026-09-09-gone-away.md").replace(
            "## Verification", "## Superseded\n\nGone.\n\n## Verification")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": note})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("does not resolve", r.stdout)

    def test_supersede_self_reference_fails(self):
        note = self.with_header(
            GOOD, "Partly-superseded-by: 2026-09-08-login-retry-race.md").replace(
            "## Verification", "## Superseded\n\nSelf.\n\n## Verification")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": note})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("itself", r.stdout)

    def test_supersede_cycle_fails(self):
        a = self.with_header(GOOD, "Partly-superseded-by: 2026-09-09-login-retry-race.md").replace(
            "## Verification", "## Superseded\n\nA.\n\n## Verification")
        b = self.with_header(GOOD, "Partly-superseded-by: 2026-09-08-login-retry-race.md").replace(
            "## Verification", "## Superseded\n\nB.\n\n## Verification")
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": a,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": b,
        })
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("cycle", r.stdout)

    def test_superseded_by_outside_archive_fails(self):
        note = self.with_header(
            GOOD, "Superseded-by: 2026-09-09-login-retry-race.md").replace(
            "## Verification", "## Superseded\n\nGone.\n\n## Verification")
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": note,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": GOOD,
        })
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("archived", r.stdout)

    def test_superseded_by_in_archive_passes(self):
        archived = GOOD.replace(
            "Status: implemented",
            f"Status: implemented\nArchived: {date.today():%Y-%m-%d}\n"
            "Superseded-by: 2026-09-09-login-retry-race.md", 1)
        r = self.run_verifier({
            "archived/bug-fix/2026-09-01-login-retry-race.md": archived,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": GOOD,
        }, extra=["--seal"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_unknown_supersede_kind_is_a_header_error(self):
        note = self.with_header(GOOD, "Supersedes: 2026-09-09-login-retry-race.md")
        r = self.run_verifier({
            "implemented/bug-fix/2026-09-08-login-retry-race.md": note,
            "implemented/bug-fix/2026-09-09-login-retry-race.md": GOOD,
        })
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("blank", r.stdout)


class TestCrossClassBindingsAndHotFiles(unittest.TestCase):
    """Bindings are checked for every class, and a hot file is an error.

    Both checks exist because the advisory --metrics report was ignored: test
    lists outside `## Verification` rotted unseen, and four notes binding one
    file made every edit to it read four notes.
    """

    ARCH = ("# Agent Note: Widget cache lives beside the store\n\n"
            "Status: implemented\n\n"
            "## Problem\n\nThe cache was rebuilt on every read.\n\n"
            "## Decision\n\nKeep the cache beside the store.\n\n"
            "## Alternatives considered\n\n**No cache.** Rejected: every read pays the store.\n\n"
            "## Consequences\n\nReads are cheap; the cache must be invalidated on write.\n\n"
            "## Bound tests\n\n")

    def run_verifier(self, files, extra=None, repo_files=("tests/test_login.py",)):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for f in repo_files:
                p = root / f
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, files)
            return _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)] + (extra or []),
                capture_output=True, text=True)

    def arch_note(self, binding, day="2026-09-08"):
        return self.ARCH + f"- `{binding}`\n"

    def test_non_bugfix_binding_target_checked(self):
        """A dead binding in an architecture note is an error, not silence."""
        note = self.arch_note("tests/test_gone.py::test_retry")
        r = self.run_verifier(
            {"implemented/architecture/2026-09-08-widget-cache.md": note})
        self.assertNotEqual(r.returncode, 0)
        # The message names the whole binding, not just the file: one note
        # often bound several tests of a deleted file.
        self.assertIn("binding target not found: `tests/test_gone.py::test_retry`",
                      r.stdout)

    def test_bugfix_binding_outside_verification_checked(self):
        """A dead binding outside ## Verification rots as loudly as one in it."""
        body = GOOD.replace(
            "One in-flight retry at a time.",
            "One in-flight retry at a time. Mirrored by "
            "`tests/test_gone.py::test_retry`.")
        r = self.run_verifier(
            {"implemented/bug-fix/2026-09-08-login-retry-race.md": body})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("binding target not found: `tests/test_gone.py::test_retry`",
                      r.stdout)

    def test_non_bugfix_live_binding_passes(self):
        note = self.arch_note("tests/test_login.py::test_retry")
        r = self.run_verifier(
            {"implemented/architecture/2026-09-08-widget-cache.md": note})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_non_bugfix_missing_anchor_warns_only(self):
        """A live file whose anchor was renamed warns; it does not fail the gate."""
        note = self.arch_note("tests/test_login.py::test_renamed_away")
        r = self.run_verifier(
            {"implemented/architecture/2026-09-08-widget-cache.md": note})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("anchor `test_renamed_away` not found", r.stdout)

    def four_notes(self):
        return {
            f"implemented/architecture/2026-09-0{i}-widget-{i}.md":
                self.arch_note("tests/test_login.py::test_retry", day=f"2026-09-0{i}")
            for i in range(1, 5)
        }

    def test_hot_file_is_advisory_by_default(self):
        r = self.run_verifier(self.four_notes())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_hot_file_over_limit_errors_when_opted_in(self):
        r = self.run_verifier(self.four_notes(), extra=["--max-bindings", "3"])
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("tests/test_login.py: bound by 4 notes (limit 3)", r.stdout)
        for i in range(1, 5):
            self.assertIn(f"2026-09-0{i}-widget-{i}.md", r.stdout)
        self.assertIn("consolidate them into one note per mechanism", r.stdout)

    def test_mentions_do_not_count_toward_the_limit(self):
        """A `Proved:` line naming the test runner is not a binding.

        Four notes each running `./test -run ...` once made the gate fire on the
        runner itself, where no consolidation applies. Each note here binds a
        different file, so only the shared *mention* could trip the gate.
        """
        names = ["test_login", "test_a", "test_b", "test_c"]
        files = {}
        for i, name in enumerate(names, 1):
            body = (self.ARCH
                    + f"- `tests/{name}.py::test_retry`\n\n"
                    + "Proved: ran `./test -run '^TestRetry$'`; red before, green after.\n")
            files[f"implemented/architecture/2026-09-0{i}-widget-{i}.md"] = body
        r = self.run_verifier(
            files, repo_files=tuple(f"tests/{n}.py" for n in names))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_hot_file_at_limit_passes(self):
        three = {k: v for k, v in list(self.four_notes().items())[:3]}
        r = self.run_verifier(three)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_hot_file_disabled_with_zero(self):
        r = self.run_verifier(self.four_notes(), extra=["--max-bindings", "0"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_hot_file_threshold_is_configurable(self):
        two = {k: v for k, v in list(self.four_notes().items())[:2]}
        r = self.run_verifier(two, extra=["--max-bindings", "1"])
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("bound by 2 notes (limit 1)", r.stdout)

    def test_proposed_notes_do_not_count_toward_the_limit(self):
        """A proposal names tests that may not exist yet; it is not a lock."""
        files = {}
        for i in range(1, 5):
            body = (self.ARCH
                    .replace("Status: implemented", "Status: proposed")
                    .replace("## Decision", "## Proposal")
                    .replace("## Consequences", "## Acceptance criteria")
                    + "\n## Risks\n\nA stale entry serves old data.\n")
            files[f"proposed/architecture/2026-09-0{i}-widget-{i}.md"] = body
        r = self.run_verifier(files)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_archived_notes_do_not_count_toward_the_limit(self):
        """Archived notes are sealed history; they cannot be consolidated."""
        files = {k: v for k, v in list(self.four_notes().items())[:3]}
        files["archived/architecture/2026-09-05-widget-old.md"] = (
            "# Agent Note: Widget cache lives beside the store\n\n"
            "Status: implemented\n"
            "Archived: 2026-09-06\n\n"
            "## Problem\n\nThe cache was rebuilt on every read.\n\n"
            "## Decision\n\nKeep the cache beside the store.\n\n"
            "## Alternatives considered\n\n**No cache.** Rejected: every read pays the store.\n\n"
            "## Consequences\n\nReads are cheap; the cache must be invalidated on write.\n\n"
            "## Bound tests\n\n"
            "- `tests/test_login.py::test_retry`\n")
        r = self.run_verifier(files, extra=["--seal"])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)


class TestFindNotes(unittest.TestCase):
    def test_find_matches_body_and_prints_tests(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD,
                "implemented/bug-fix/2026-09-09-unrelated-topic.md":
                    GOOD.replace("Fix login retry race", "Something else entirely")
                        .replace("Retries overlap and double-submit.", "Unrelated problem.")
                        .replace("Serialize retries behind a latch.", "Unrelated decision.")
                        .replace("disabled the latch", "disabled the unrelated guard"),
            })
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--find", "latch"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("implemented/bug-fix/2026-09-08-login-retry-race.md", r.stdout)
            self.assertIn("tests/test_login.py", r.stdout)
            self.assertNotIn("unrelated-topic", r.stdout)

    def test_find_with_no_match_reports_zero(self):
        with tempfile.TemporaryDirectory() as tmp:
            notes = Path(tmp) / "notes"
            write_tree(notes, {"implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--find", "nothing-matches-this"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("0 note(s) matched", r.stdout)


class TestGenericOptimizations(unittest.TestCase):
    """Dedupe, per-note disable, baseline, changed-only, archived scaffold."""

    def run_verifier(self, files, extra=None, repo_files=("tests/test_login.py",)):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for f in repo_files:
                p = root / f
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, files)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)] + (extra or []),
                capture_output=True, text=True)
            return r

    def test_archived_scaffold_uses_implemented_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "arch-topic", "--class", "bug-fix", "--status", "archived",
                 "--test", "tests/test_login.py",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            created = list(notes.rglob("*.md"))
            self.assertEqual(len(created), 1)
            lines = created[0].read_text(encoding="utf-8").splitlines()
            self.assertEqual(lines[2], "Status: implemented")
            self.assertTrue(lines[3].startswith("Archived: "))

    def test_dangling_note_warns_once(self):
        good = GOOD + "\nSee `2026-09-01-renamed-away.md` for the earlier decision.\n"
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(r.stdout.count("2026-09-01-renamed-away.md"), 1)
        self.assertIn("references note", r.stdout)
        self.assertNotIn("bare filename", r.stdout)

    def test_per_note_disable(self):
        good = (GOOD + "\nSee `2026-09-01-renamed-away.md`.\n\n"
                "<!-- verify-disable: note-ref, bare-resolution -->\n")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("2026-09-01-renamed-away.md", r.stdout)

    def test_baseline_update_and_suppress(self):
        import json
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md":
                    GOOD + "\nSee `2026-09-01-renamed-away.md`.\n"})
            base = root / "baseline.json"
            r1 = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--baseline", str(base), "--update-baseline"],
                capture_output=True, text=True)
            self.assertEqual(r1.returncode, 0, r1.stdout + r1.stderr)
            data = json.loads(base.read_text(encoding="utf-8"))
            self.assertIn("warnings", data)
            self.assertTrue(data["warnings"])
            # Portable keys: no absolute temp path leaks into the baseline.
            self.assertNotIn(str(root), json.dumps(data))
            r2 = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--baseline", str(base)],
                capture_output=True, text=True)
            self.assertEqual(r2.returncode, 0, r2.stdout + r2.stderr)
            self.assertNotIn("WARNING", r2.stdout)

    def test_changed_only_limits_warnings_but_not_errors(self):
        import shutil
        if shutil.which("git") is None:
            self.skipTest("git not available")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(["git", "init", "-q"], cwd=root, check=True,
                           capture_output=True)
            subprocess.run(["git", "config", "user.email", "t@t"],
                           cwd=root, check=True, capture_output=True)
            subprocess.run(["git", "config", "user.name", "t"],
                           cwd=root, check=True, capture_output=True)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-a.md":
                    GOOD + "\nSee `2026-09-01-gone-a.md`.\n",
                "implemented/bug-fix/2026-09-08-b.md": GOOD,
            })
            subprocess.run(["git", "add", "."], cwd=root, check=True,
                           capture_output=True)
            subprocess.run(["git", "commit", "-qm", "init"], cwd=root, check=True,
                           capture_output=True)
            (notes / "implemented" / "bug-fix" / "2026-09-08-b.md").write_text(
                GOOD + "\nSee `2026-09-02-gone-b.md`.\n", encoding="utf-8")
            subprocess.run(["git", "add", "."], cwd=root, check=True,
                           capture_output=True)
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--changed-only", "--base", "HEAD"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertNotIn("2026-09-01-gone-a.md", r.stdout)
            self.assertIn("2026-09-02-gone-b.md", r.stdout)

    def test_changed_only_subdir_repo_root(self):
        import shutil
        if shutil.which("git") is None:
            self.skipTest("git not available")
        with tempfile.TemporaryDirectory() as tmp:
            top = Path(tmp)
            sub = top / "sub"
            notes = sub / "notes"
            (sub / "tests").mkdir(parents=True)
            (sub / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-a.md": GOOD,
                "implemented/bug-fix/2026-09-08-b.md": GOOD,
            })
            for args in (["git", "init", "-q"],
                         ["git", "config", "user.email", "t@t"],
                         ["git", "config", "user.name", "t"]):
                subprocess.run(args, cwd=top, check=True, capture_output=True)
            subprocess.run(["git", "add", "."], cwd=top, check=True,
                           capture_output=True)
            subprocess.run(["git", "commit", "-qm", "init"], cwd=top, check=True,
                           capture_output=True)
            # Tracked change inside the subdir repo-root: must stay visible.
            (notes / "implemented" / "bug-fix" / "2026-09-08-a.md").write_text(
                GOOD + "\nSee `2026-09-01-gone-sub.md`.\n", encoding="utf-8")
            # Untracked note in the same subdir: must stay visible too.
            (notes / "implemented" / "bug-fix" / "2026-09-08-c.md").write_text(
                GOOD + "\nSee `2026-09-02-gone-new.md`.\n", encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(sub),
                 "--changed-only", "--base", "HEAD"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("2026-09-01-gone-sub.md", r.stdout)
            self.assertIn("2026-09-02-gone-new.md", r.stdout)

    def test_changed_only_gitignored_notes_still_warn(self):
        import shutil
        if shutil.which("git") is None:
            self.skipTest("git not available")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for args in (["git", "init", "-q"],
                         ["git", "config", "user.email", "t@t"],
                         ["git", "config", "user.name", "t"]):
                subprocess.run(args, cwd=root, check=True, capture_output=True)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            (root / ".gitignore").write_text("notes-ignored/\n", encoding="utf-8")
            subprocess.run(["git", "add", "."], cwd=root, check=True,
                           capture_output=True)
            subprocess.run(["git", "commit", "-qm", "init"], cwd=root, check=True,
                           capture_output=True)
            notes = root / "notes-ignored"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-a.md":
                    GOOD + "\nSee `2026-09-01-gone-ignored.md`.\n"})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--changed-only", "--base", "HEAD"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("2026-09-01-gone-ignored.md", r.stdout)

    def test_anchor_disable_is_warning_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text(
                "def test_present():\n    pass\n", encoding="utf-8")
            notes = root / "notes"
            body = GOOD.replace(
                "Covered by `tests/test_login.py`.",
                "Bound to `tests/test_login.py::test_missing`.")
            body += "\n<!-- verify-disable: anchor -->\n"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": body})
            plain = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
            self.assertNotIn("anchor", plain.stdout)
            strict = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--strict-anchors"],
                capture_output=True, text=True)
            self.assertNotEqual(strict.returncode, 0)
            self.assertIn("anchor", strict.stdout)

    def test_fenced_disable_comment_is_ignored(self):
        good = (GOOD + "\nSee `2026-09-01-gone-fenced.md`.\n\n"
                "```\n<!-- verify-disable: all -->\n```\n")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("2026-09-01-gone-fenced.md", r.stdout)

    def test_update_baseline_with_changed_only_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--baseline", str(root / "b.json"), "--update-baseline",
                 "--changed-only"],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("changed-only", r.stderr)

    def test_baseline_version_check(self):
        import json
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            bad = root / "bad.json"
            bad.write_text(json.dumps({"version": 999, "warnings": []}),
                           encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--baseline", str(bad)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("baseline", r.stdout)
            legacy = root / "legacy.json"
            legacy.write_text(json.dumps({"warnings": []}), encoding="utf-8")
            r2 = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--baseline", str(legacy)],
                capture_output=True, text=True)
            self.assertEqual(r2.returncode, 0, r2.stdout + r2.stderr)

    def test_supersedes_help_names_successor(self):
        r = subprocess.run(
            [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"), "--help"],
            capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("successor", r.stdout)
        self.assertIn("Superseded-by", r.stdout)

    def test_inline_code_span_disable_is_ignored(self):
        good = (GOOD + "\nSee `2026-09-01-gone-inline.md`.\n\n"
                "`<!-- verify-disable: all -->`\n")
        r = self.run_verifier({"implemented/bug-fix/2026-09-08-login-retry-race.md": good})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("2026-09-01-gone-inline.md", r.stdout)

    def test_warning_key_short_prefix(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location(
            "verify_notes", SKILL_DIR / "scripts" / "verify-notes.py")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        key = module.warning_key(
            "WARNING: notes/implemented/bug-fix/2026-09-08-a.md: "
            "see `tests/test_notes.py`",
            Path("notes"), Path("."))
        self.assertTrue(key.startswith("WARNING: $NOTES/"), key)
        self.assertIn("test_notes.py", key)


class TestArchiveFlow(unittest.TestCase):
    """One-step archive, duplicate basenames, translations, install check."""

    def test_archive_moves_adds_header_and_seals(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-01-old-decision.md": GOOD,
                "implemented/bug-fix/2026-09-09-new-decision.md": GOOD,
            })
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "--archive", "2026-09-01-old-decision.md",
                 "--by", "2026-09-09-new-decision.md",
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            dst = notes / "archived" / "bug-fix" / "2026-09-01-old-decision.md"
            self.assertFalse(
                (notes / "implemented" / "bug-fix" / "2026-09-01-old-decision.md").exists())
            lines = dst.read_text(encoding="utf-8").splitlines()
            self.assertEqual(lines[2], "Status: implemented")
            self.assertTrue(lines[3].startswith("Archived: "))
            self.assertEqual(lines[4], "Superseded-by: 2026-09-09-new-decision.md")
            self.assertTrue((notes / "archived" / "manifest.json").exists())
            v = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(v.returncode, 0, v.stdout + v.stderr)

    def test_archive_missing_old_fails_without_touching_tree(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-09-new-decision.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "--archive", "2026-09-01-nope.md",
                 "--successor", "2026-09-09-new-decision.md",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertTrue(
                (notes / "implemented" / "bug-fix" / "2026-09-09-new-decision.md").exists())
            self.assertFalse((notes / "archived").exists())

    def test_archive_rejects_proposed_successor_without_touching_old_note(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-01-old-decision.md": GOOD,
                "proposed/bug-fix/2026-09-09-new-decision.md": GOOD,
            })
            old = notes / "implemented" / "bug-fix" / "2026-09-01-old-decision.md"
            before = old.read_text(encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "--archive", "2026-09-01-old-decision.md",
                 "--successor", "2026-09-09-new-decision.md",
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("not an implemented note", r.stderr)
            self.assertTrue(old.exists())
            self.assertEqual(old.read_text(encoding="utf-8"), before)

    def test_archive_missing_successor_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-01-old-decision.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "new-note.py"),
                 "--archive", "2026-09-01-old-decision.md",
                 "--successor", "2026-09-09-gone.md",
                 "--notes-dir", str(notes)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("successor", r.stderr)
            self.assertTrue(
                (notes / "implemented" / "bug-fix" / "2026-09-01-old-decision.md").exists())

    def test_duplicate_basename_fails(self):
        feature = GOOD.replace(
            "Covered by `tests/test_login.py`.\n\n"
            "Proved: temporarily disabled the latch \u2192 the test above failed as expected, then reverted.",
            "No test binding needed for non-bug-fix classes.")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-same-name.md": GOOD,
                "implemented/feature/2026-09-08-same-name.md": feature,
            })
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("duplicate", r.stdout)

    def test_zh_translation_sibling_is_skipped(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD,
                "implemented/bug-fix/2026-09-08-login-retry-race.zh.md":
                    "garbage, not a note at all\n",
            })
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_check_install_ok_and_missing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            hook = root / ".git" / "hooks" / "pre-commit"
            hook.parent.mkdir(parents=True)
            hook.write_text(
                "#!/bin/sh\npython3 regression-notes/scripts/verify-notes.py "
                "--notes-dir .agents/notes || exit 1\n", encoding="utf-8")
            run = lambda: _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--check-install"],
                capture_output=True, text=True)
            ok = run()
            self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
            self.assertIn("INSTALLED", ok.stdout)
            hook.unlink()
            missing = run()
            self.assertNotEqual(missing.returncode, 0)
            self.assertIn("NOT INSTALLED", missing.stdout)

    def test_check_install_ci_query_only_is_not_installed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            workflow = root / ".github" / "workflows" / "ci.yml"
            workflow.parent.mkdir(parents=True)
            workflow.write_text(
                "jobs:\n  test:\n    steps:\n"
                "      - name: Suggest\n"
                "        run: >-\n"
                "          python3 regression-notes/scripts/verify-notes.py "
                "--notes-dir .agents/notes\n"
                "          --suggest\n", encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--check-install"], capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("NOT INSTALLED", r.stdout)

    def test_check_install_ci_verifier_is_installed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            workflow = root / ".github" / "workflows" / "ci.yml"
            workflow.parent.mkdir(parents=True)
            workflow.write_text(
                "jobs:\n  test:\n    steps:\n"
                "      - name: Verify\n"
                "        run: |\n"
                "          python3 regression-notes/scripts/verify-notes.py "
                "--notes-dir .agents/notes\n", encoding="utf-8")
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--check-install"], capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("INSTALLED", r.stdout)

    def test_base_without_changed_only_warns(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": GOOD})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root),
                 "--base", "HEAD"],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("ignoring --base", r.stderr)

    def test_nospace_disable_comment_works(self):
        good = (GOOD + "\nSee `2026-09-01-gone-nospace.md`.\n\n"
                "<!-- verify-disable:note-ref-->")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text("x", encoding="utf-8")
            notes = root / "notes"
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": good})
            r = _run_cli(
                [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
                 "--notes-dir", str(notes), "--repo-root", str(root)],
                capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertNotIn("2026-09-01-gone-nospace.md", r.stdout)


class TestSealDigestAndArchivedAnchors(unittest.TestCase):
    """Digest stability across checkouts, the --reseal migration path, and the
    archived exemption from live test-anchor binding."""

    def tree(self, tmp):
        root = Path(tmp)
        (root / "tests").mkdir()
        (root / "tests" / "test_login.py").write_text(
            "def test_retry_after_lockout():\n    pass\n", encoding="utf-8")
        notes = root / "notes"
        write_tree(notes, {"archived/bug-fix/2026-09-01-login-retry-race.md": ARCHIVED_GOOD})
        return root, notes

    def run_verifier(self, notes, root, *extra):
        return _run_cli(
            [sys.executable, str(SKILL_DIR / "scripts" / "verify-notes.py"),
             "--notes-dir", str(notes), "--repo-root", str(root), *extra],
            capture_output=True, text=True)

    def test_digest_ignores_line_endings(self):
        """A checkout's line endings are not a modification: the seal hashes
        LF-normalised content, so a CRLF working tree verifies against a manifest
        sealed elsewhere (and vice versa)."""
        with tempfile.TemporaryDirectory() as tmp:
            root, notes = self.tree(tmp)
            note = notes / "archived" / "bug-fix" / "2026-09-01-login-retry-race.md"
            # Byte-exact writes, not write_text: on Windows that helper translates
            # newlines, which would make both halves CRLF and hide the defect.
            note.write_bytes(ARCHIVED_GOOD.replace("\n", "\r\n").encode("utf-8"))
            sealed = self.run_verifier(notes, root, "--seal")
            self.assertEqual(sealed.returncode, 0, sealed.stdout + sealed.stderr)

            note.write_bytes(ARCHIVED_GOOD.encode("utf-8"))
            verified = self.run_verifier(notes, root)
            self.assertEqual(verified.returncode, 0, verified.stdout + verified.stderr)

    def test_seal_never_rewrites_but_reseal_migrates(self):
        """--seal is append-only (a tampered note stays red and the manifest is
        untouched); --reseal is the explicit tooling-migration path and names
        every entry it rewrites."""
        with tempfile.TemporaryDirectory() as tmp:
            root, notes = self.tree(tmp)
            note = notes / "archived" / "bug-fix" / "2026-09-01-login-retry-race.md"
            manifest = notes / "archived" / "manifest.json"
            self.assertEqual(self.run_verifier(notes, root, "--seal").returncode, 0)
            before = manifest.read_bytes()

            note.write_text(ARCHIVED_GOOD + "\nTampered.\n", encoding="utf-8")
            still_red = self.run_verifier(notes, root, "--seal")
            self.assertNotEqual(still_red.returncode, 0)
            self.assertEqual(manifest.read_bytes(), before)

            migrated = self.run_verifier(notes, root, "--reseal")
            self.assertEqual(migrated.returncode, 0, migrated.stdout + migrated.stderr)
            self.assertIn(
                "resealed archived/bug-fix/2026-09-01-login-retry-race.md", migrated.stdout)
            self.assertNotEqual(manifest.read_bytes(), before)
            self.assertEqual(self.run_verifier(notes, root).returncode, 0)

    def test_dump_anchors_skips_archived_notes(self):
        """Archived notes are frozen and sealed, so they cannot follow a renamed
        or retired test: their anchors must not reach the CI test-list check."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "tests").mkdir()
            (root / "tests" / "test_login.py").write_text(
                "def test_retry_after_lockout():\n    pass\n", encoding="utf-8")
            notes = root / "notes"
            live = GOOD.replace(
                "Covered by `tests/test_login.py`.\n\n"
                "Proved: temporarily disabled the latch → the test above failed as expected, then reverted.",
                "Covered by `tests/test_login.py::test_retry_after_lockout`.")
            retired = ARCHIVED_GOOD.replace(
                "Covered by `tests/test_login.py`.\n\n"
                "Proved: temporarily disabled the latch → the test above failed as expected, then reverted.",
                "Covered by `tests/test_login.py::test_retired_long_ago`.")
            outside = live.replace(
                "Covered by `tests/test_login.py::test_retry_after_lockout`.",
                "Covered by `tests/test_login.py`.")
            outside = outside.replace(
                "One in-flight retry at a time.",
                "One in-flight retry at a time. Mirrored by "
                "`tests/test_login.py::test_retry_after_lockout`.")
            write_tree(notes, {
                "implemented/bug-fix/2026-09-08-login-retry-race.md": live,
                "implemented/bug-fix/2026-09-09-outside-verification.md": outside,
                "proposed/bug-fix/2026-09-10-planned-test.md": live.replace(
                    "Status: implemented", "Status: proposed").replace(
                    "test_retry_after_lockout", "test_planned"),
                "archived/bug-fix/2026-09-01-login-retry-race.md": retired,
            })

            dumped = self.run_verifier(notes, root, "--dump-anchors")
            self.assertEqual(dumped.returncode, 0, dumped.stdout + dumped.stderr)
            self.assertEqual(dumped.stdout.count(
                "tests/test_login.py::test_retry_after_lockout"), 2)
            self.assertNotIn("test_retired_long_ago", dumped.stdout)
            self.assertNotIn("test_planned", dumped.stdout)


if __name__ == "__main__":
    unittest.main()
