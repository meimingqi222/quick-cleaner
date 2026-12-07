"""new-note.py --install: wires the notes tree and pre-commit hook, is idempotent,
never edits a foreign hook or agent instruction file, and leaves a hook that runs."""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SKILL_DIR = Path(__file__).resolve().parent.parent
NEW_NOTE = SKILL_DIR / "scripts" / "new-note.py"


def git_repo(root):
    subprocess.run(["git", "init", "-q", str(root)], check=True)
    return root


class TestInstall(unittest.TestCase):
    def install(self, repo, *extra):
        return subprocess.run(
            [sys.executable, str(NEW_NOTE), "--install", "--repo-root", str(repo),
             "--notes-dir", str(repo / ".agents" / "notes"), *extra],
            capture_output=True, text=True, encoding="utf-8")

    def test_fresh_repo_is_installed_and_hook_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.install(repo)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("INSTALLED", r.stdout)
            self.assertTrue((repo / ".agents" / "notes" / "README.md").is_file())
            hook = repo / ".git" / "hooks" / "pre-commit"
            self.assertTrue(os.access(hook, os.X_OK))
            hook_text = hook.read_text()
            self.assertIn('--notes-dir ".agents/notes"', hook_text)
            self.assertIn("--suggest --staged", hook_text)
            self.assertIn("--stale --staged", hook_text)
            self.assertFalse((repo / "AGENTS.md").exists())
            self.assertIn("agent docs: left unchanged", r.stdout)
            # The installed hook is a real gate: it runs and passes on the empty tree.
            # Executing a `#!/bin/sh` hook needs a POSIX shell on PATH; without
            # one (a bare Windows box) the hook's *content* is still asserted
            # above, so skip the run rather than failing the suite.
            if shutil.which("sh") is None:
                self.skipTest("no POSIX shell on PATH to execute the hook")
            run = subprocess.run(["sh", str(hook)], cwd=repo, capture_output=True,
                                 text=True, encoding="utf-8")
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
            self.assertIn("suggest:", run.stdout)
            self.assertIn("bound-changes:", run.stdout + run.stderr)

    def test_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            self.install(repo)
            r = self.install(repo)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertFalse((repo / "AGENTS.md").exists())
            self.assertIn("already", r.stdout)

    def test_existing_claude_md_is_left_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            original = "# Project\n\nExisting rules.\n"
            (repo / "CLAUDE.md").write_text(original, encoding="utf-8")
            self.install(repo)
            self.assertEqual((repo / "CLAUDE.md").read_text(), original)
            self.assertFalse((repo / "AGENTS.md").exists())

    def test_non_git_install_prints_ci_discovery_steps(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            r = self.install(repo)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("--suggest", r.stdout)
            self.assertIn("--stale", r.stdout)
            self.assertIn("add these CI steps", r.stdout)

    def test_foreign_hook_is_left_alone(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            hook = repo / ".git" / "hooks" / "pre-commit"
            hook.write_text("#!/bin/sh\nnpm run lint\n", encoding="utf-8")
            r = self.install(repo)
            self.assertNotEqual(r.returncode, 0)
            self.assertEqual(hook.read_text(), "#!/bin/sh\nnpm run lint\n")
            self.assertIn("add this line to it yourself", r.stdout)

    def test_dry_run_writes_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.install(repo, "--dry-run")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("would create", r.stdout)
            self.assertFalse((repo / ".agents").exists())
            self.assertFalse((repo / "AGENTS.md").exists())
            self.assertFalse((repo / ".git" / "hooks" / "pre-commit").exists())

    def test_dry_run_requires_install(self):
        r = subprocess.run([sys.executable, str(NEW_NOTE), "--dry-run", "x"],
                           capture_output=True, text=True)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("--dry-run is only valid with --install", r.stderr)


class TestImplementedWarnsWithoutGate(unittest.TestCase):
    """An ungated tree warns but still accepts a useful implemented note."""

    def new_note(self, repo, *extra):
        return subprocess.run(
            [sys.executable, str(NEW_NOTE), "--repo-root", str(repo),
             "--notes-dir", str(repo / ".agents" / "notes"), *extra],
            capture_output=True, text=True, encoding="utf-8")

    def install_gate(self, repo):
        return subprocess.run(
            [sys.executable, str(NEW_NOTE), "--install", "--repo-root", str(repo),
             "--notes-dir", str(repo / ".agents" / "notes")],
            capture_output=True, text=True, encoding="utf-8")

    def test_implemented_warns_without_a_gate(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.new_note(repo, "--status", "implemented",
                              "--class", "architecture", "probe")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("WARNING", r.stderr)
            self.assertIn("not wired", r.stderr)
            self.assertTrue((repo / ".agents" / "notes" / "implemented").exists())

    def test_implemented_allowed_with_an_explicit_reason(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.new_note(repo, "--status", "implemented",
                              "--class", "architecture",
                              "--allow-ungated", "probe: deliberately unwired",
                              "probe")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("WARNING", r.stderr)
            self.assertTrue((repo / ".agents" / "notes" / "implemented"
                             / "architecture").is_dir())

    def test_proposed_needs_no_gate(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.new_note(repo, "--status", "proposed",
                              "--class", "architecture", "probe")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_allow_ungated_is_rejected_for_non_implemented(self):
        """The escape hatch only makes sense where the gate is enforced."""
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            r = self.new_note(repo, "--status", "proposed",
                              "--class", "architecture",
                              "--allow-ungated", "not needed here", "probe")
            self.assertNotEqual(r.returncode, 0)
            self.assertIn("--allow-ungated is only valid with --status implemented",
                          r.stderr)

    def test_implemented_ok_once_the_gate_is_installed(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = git_repo(Path(tmp))
            installed = self.install_gate(repo)
            self.assertEqual(installed.returncode, 0, installed.stdout + installed.stderr)
            r = self.new_note(repo, "--status", "implemented",
                              "--class", "architecture", "probe")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)


if __name__ == "__main__":
    unittest.main()
