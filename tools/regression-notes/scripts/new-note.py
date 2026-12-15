#!/usr/bin/env python3
"""Scaffold a new regression note, or archive an implemented one in one step.

Usage:
    python3 new-note.py --class bug-fix --status proposed|implemented|rejected|archived "short topic slug" \
        [--test tests/test_...] [--reason "why rejected"] \
        [--supersedes <note.md>] [--partly-supersedes <note.md>] [--notes-dir .agents/notes]

    python3 new-note.py --archive <old-note.md> --successor <new-note.md> \
        [--notes-dir .agents/notes] [--repo-root .]

    python3 new-note.py --retire <archived-note.md> --reason "why it no longer matters" \
        [--notes-dir .agents/notes]

The class set is read from the verifier, so it is defined in exactly one place
(the verifier's CLASSES constant) and this script cannot drift from the gate.
`--status archived` scaffolds `Status: implemented` plus an `Archived:` line,
per the gate's archived grammar.
`--archive` moves an implemented note to `archived/`, adds `Archived:` plus
`Superseded-by:`, then verifies and seals in the same step.
`--retire` deletes an archived note whose subject no longer exists and records
the retirement in the seal manifest, so the tree can shrink without the gate
mistaking a deliberate removal for tampering. Git history keeps the text.
Before scaffolding, the notes already citing the same test files are listed:
updating the note that owns a mechanism beats adding another one beside it.
"""

import argparse
import importlib.util
import os
import json
import re
import shlex
import sys
from datetime import date
from pathlib import Path

HERE = Path(__file__).resolve().parent
TEMPLATES = HERE.parent / "templates"


def load_verifier():
    """Import the sibling verifier so CLASSES has a single definition.

    Importing it also applies the verifier's force_utf8_output(): this script
    writes note files and prints reasons, and a locale-encoded write would
    make a note unreadable to the UTF-8 gate.
    """
    path = HERE / "verify-notes.py"
    spec = importlib.util.spec_from_file_location("verify_notes", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


VERIFIER = load_verifier()

def template_for(cls):
    """The skeleton for `cls`, falling back to the generic one."""
    specific = TEMPLATES / f"{cls}.md"
    return specific if specific.exists() else TEMPLATES / "generic.md"


def is_implemented_note(notes, path):
    """Whether `path` is a valid note under implemented/<class>/."""
    try:
        parts = path.relative_to(notes).parts
    except ValueError:
        return False
    if len(parts) != 3 or parts[0] != "implemented" or parts[1] not in VERIFIER.CLASSES:
        return False
    lines = path.read_text(encoding="utf-8-sig", errors="ignore").splitlines()
    return len(lines) > 2 and lines[2].strip() == "Status: implemented"


def verifier_args(args, notes, *extra):
    """Verifier arguments carrying the repository's project-specific gate options."""
    out = ["--notes-dir", str(notes), "--repo-root", str(args.repo_root)]
    if getattr(args, "strict_anchors", False):
        out.append("--strict-anchors")
    for prefix in getattr(args, "retired_prefix", None) or []:
        out.extend(["--retired-prefix", prefix])
    out.extend(extra)
    return out


def verifier_command_text(args, notes, *extra):
    return " ".join(shlex.quote(x) for x in
                    ["python3", "verify-notes.py", *verifier_args(args, notes, *extra)])


def do_archive(ap, args):
    """Move an implemented note to `archived/` with its supersede pointer,
    then verify and seal in the same step. Returns a process exit code."""
    notes = Path(args.notes_dir)
    old_name = Path(args.archive).name
    succ_name = Path(args.successor).name
    if old_name == succ_name:
        ap.error("--archive and --successor name the same note")

    impl = notes / "implemented"
    matches = []
    if impl.is_dir():
        for cls_dir in sorted(impl.iterdir()):
            if cls_dir.is_dir() and cls_dir.name in VERIFIER.CLASSES:
                cand = cls_dir / old_name
                if cand.is_file():
                    matches.append((cls_dir.name, cand))
    if not matches:
        ap.error(f"no implemented note named {old_name} under {impl}")
    if len(matches) > 1:
        ap.error(f"ambiguous {old_name} (duplicate basenames -- fix first)")

    cls, src = matches[0]
    succ_files = [p for p in notes.rglob(succ_name) if p.is_file()]
    if not succ_files:
        ap.error(f"successor {succ_name} does not resolve to a note in this tree")
    if any(p.resolve() == src.resolve() for p in succ_files):
        ap.error(f"successor {succ_name} is the note being archived")
    live = [p for p in succ_files if is_implemented_note(notes, p)]
    if not live:
        ap.error(f"successor {succ_name} is not an implemented note; proposals "
                 f"and archived notes cannot own current authority")

    text = src.read_text(encoding="utf-8-sig")
    lines = text.splitlines()
    if (len(lines) < 4 or not lines[0].startswith("# Agent Note:")
            or lines[2].strip() != "Status: implemented"):
        ap.error(f"{src} is not an implemented note "
                 f"(expected `# Agent Note:` / blank / `Status: implemented`)")
    if any(ln.strip().startswith("Superseded-by:") for ln in lines[3:10]):
        ap.error(f"{src} already has a `Superseded-by:` line; edit it by hand")

    lines.insert(3, f"Archived: {date.today():%Y-%m-%d}")
    lines.insert(4, f"Superseded-by: {succ_name}")
    dst_dir = notes / "archived" / cls
    dst_dir.mkdir(parents=True, exist_ok=True)
    dst = dst_dir / old_name
    if dst.exists():
        ap.error(f"already exists: {dst}")
    dst.write_text("\n".join(lines) + "\n", encoding="utf-8")
    src.unlink()
    print(f"archived {src} -> {dst}")

    rc = VERIFIER.main(verifier_args(args, notes, "--seal"))
    if rc != 0:
        print(f"archive done, seal deferred (exit {rc}): fix the errors "
              f"above, then re-run `{verifier_command_text(args, notes, '--seal')}`",
              file=sys.stderr)
    return rc


def do_retire(ap, args):
    """Delete an archived note and record a retirement entry in the manifest,
    then verify. Returns a process exit code."""
    notes = Path(args.notes_dir)
    name = Path(args.retire).name
    if not args.reason.strip():
        ap.error("--retire requires --reason")
    archived = notes / "archived"
    found = [p for p in archived.rglob(name) if p.is_file()] if archived.is_dir() else []
    if not found:
        ap.error(f"no archived note named {name} under {archived}; only archived notes "
                 f"are retired (an implemented note can simply be deleted or archived)")
    if len(found) > 1:
        ap.error(f"ambiguous {name} (duplicate basenames -- fix first)")
    target = found[0]
    # A header pointer at the note would dangle; a prose mention only warns later.
    for md in notes.rglob("*.md"):
        if md == target:
            continue
        for line in md.read_text(encoding="utf-8-sig", errors="ignore").splitlines()[:12]:
            m = VERIFIER.SUPERSEDE_RE.match(line.strip())
            if m and Path(m.group(2).strip()).name == name:
                ap.error(f"{md.relative_to(notes).as_posix()} points at {name} "
                         f"(`{m.group(1)}:`); retire or re-point that note first")
    manifest = VERIFIER.load_manifest(notes)
    if manifest is None:
        ap.error(f"{archived}/{VERIFIER.MANIFEST_NAME} is not a JSON object")
    rel = target.relative_to(notes).as_posix()
    digest = VERIFIER.note_digest(target)
    sealed = manifest.get(rel)
    if VERIFIER.is_retired(sealed) or sealed != digest:
        ap.error(f"{rel} is not sealed at its current content; seal the archived tree "
                 f"first and commit that state before retiring it")
    manifest[rel] = {"retired": f"{date.today():%Y-%m-%d}", "reason": args.reason.strip(),
                     "sha256": digest}
    (archived / VERIFIER.MANIFEST_NAME).write_text(
        json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    target.unlink()
    print(f"retired {rel} (recorded in {VERIFIER.MANIFEST_NAME}; git history keeps the text)")
    return VERIFIER.main(verifier_args(args, notes))


def warn_existing(notes, tests):
    """Return the live notes already citing the same test files.

    The caller prints the owners as a warning. One note per mechanism remains the
    default, but overlap is review guidance rather than a hard refusal.
    """
    files = [t.partition("::")[0] for t in tests]
    return VERIFIER.notes_citing(notes, files, include_archived=False)



def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument("slug", nargs="?", default=None,
                    help="topic slug, e.g. login-retry-race (not used with --archive)")
    ap.add_argument("--class", dest="cls", default="bug-fix", choices=VERIFIER.CLASSES)
    ap.add_argument("--status", default="proposed",
                    choices=("proposed", "implemented", "rejected", "archived"))
    ap.add_argument("--test", dest="tests", action="append", default=[],
                    help="regression test path for ## Verification, repeatable; "
                         "defaults to a `tests/...` placeholder (fails strict verification "
                         "until replaced with a real path). Write `path::anchor` to bind "
                         "one exact test.")
    ap.add_argument("--allow-duplicate", metavar="REASON", default="",
                   help="optional reason for creating a sibling note when existing "
                        "notes cite the same test file(s); overlap is otherwise a warning")
    ap.add_argument("--allow-ungated", metavar="REASON", default="",
                   help="compatibility flag; ungated trees now warn instead of refusing")
    ap.add_argument("--reason", default="",
                   help="required for --status rejected: why the proposal was declined")
    ap.add_argument("--supersedes", default="",
                    help="successor note filename that fully replaces this note "
                         "(writes `Superseded-by:`, archived notes only)")
    ap.add_argument("--partly-supersedes", dest="partly", default="",
                    help="successor note filename that partly replaces this note "
                         "(writes `Partly-superseded-by:` and adds a `## Superseded` "
                         "section to fill in)")
    ap.add_argument("--archive", metavar="OLD.md", default="",
                    help="archive the implemented note OLD.md in one step: move it to "
                         "`archived/`, add `Archived:` plus `Superseded-by:`, then "
                         "verify and seal (requires --successor)")
    ap.add_argument("--successor", "--by", dest="successor", default="", metavar="NEW.md",
                    help="successor note filename for --archive "
                         "(written as `Superseded-by:` into the archived note)")
    ap.add_argument("--retire", metavar="ARCHIVED.md", default="",
                    help="delete an archived note whose subject no longer exists, "
                         "recording the retirement in the seal manifest (needs --reason)")
    ap.add_argument("--repo-root", default=".",
                    help="repo root for the verification step of --archive/--retire "
                         "(default: .)")
    ap.add_argument("--strict-anchors", action="store_true",
                    help="forward strict anchor checking to lifecycle verification")
    ap.add_argument("--retired-prefix", action="append", default=[], metavar="PATH/",
                    help="forward a retired source prefix to lifecycle verification "
                         "(repeatable)")
    ap.add_argument("--notes-dir", default=os.environ.get("NOTES_DIR", ".agents/notes"))
    args = ap.parse_args(argv)

    if args.retire:
        if args.slug or args.archive or args.tests:
            ap.error("--retire cannot be combined with a slug, --archive, or --test")
        return do_retire(ap, args)

    if args.archive:
        if args.slug or args.tests or args.reason or args.partly or args.supersedes:
            ap.error("--archive cannot be combined with a slug, --test, --reason, "
                     "--supersedes, or --partly-supersedes")
        if args.status != "proposed":
            ap.error("--archive manages status itself; do not pass --status")
        if not args.successor:
            ap.error("--archive requires --successor NEW.md")
        return do_archive(ap, args)

    if args.status == "rejected":
        if not args.reason or not args.reason.strip():
            ap.error("--reason is required when --status rejected")
        if args.tests:
            ap.error("--test is not used for rejected notes")
    elif args.reason:
        ap.error("--reason is only valid with --status rejected")
    if args.allow_ungated and args.status != "implemented":
        ap.error("--allow-ungated is only valid with --status implemented: a "
                 "proposal or a rejection claims nothing about being verified")

    if args.supersedes and args.partly:
        ap.error("--supersedes and --partly-supersedes are mutually exclusive")
    if args.supersedes and args.status != "archived":
        ap.error("--supersedes writes `Superseded-by`, which the gate requires to live "
                 "under archived/; use --partly-supersedes, or scaffold into archived/ "
                 "by hand")

    if not args.slug:
        ap.error("slug is required (or use --archive OLD.md --successor NEW.md)")
    slug = re.sub(r"[^a-z0-9]+", "-", args.slug.lower()).strip("-")
    if not slug:
        ap.error("slug must contain ASCII letters or digits")
    target = Path(args.notes_dir) / args.status / args.cls / f"{date.today():%Y-%m-%d}-{slug}.md"
    if target.exists():
        ap.error(f"already exists: {target}")
    if args.allow_duplicate and not args.tests:
        ap.error("--allow-duplicate only makes sense with --test")
    if args.tests:
        hits = warn_existing(Path(args.notes_dir), args.tests)
        if hits:
            owners = "\n".join(f"  {h['rel']}: {h['title']}"
                               for h in hits[:5])
            if len(hits) > 5:
                owners += f"\n  ... and {len(hits) - 5} more"
            reason = args.allow_duplicate.strip()
            if reason:
                print(f"note: creating a sibling note on purpose: {reason}")
            else:
                print(f"WARNING: {len(hits)} existing note(s) already cite the same "
                      f"test file(s); update the owner unless this is a separate mechanism:\n{owners}",
                      file=sys.stderr)
            for h in hits[:5]:
                print(f"  owner: {h['rel']}: {h['title']}")

    if args.status == "implemented":
        wired, report = VERIFIER.gate_wired(Path(args.notes_dir),
                                            Path(args.repo_root))
        if not wired:
            print("WARNING: the notes verifier is not wired into this repository; "
                  "the note is still useful, but nothing will check it automatically:\n"
                  + "\n".join(f"  {line}" for line in report), file=sys.stderr)

    text = template_for(args.cls).read_text(encoding="utf-8-sig")

    # Status line, plus the optional archived/supersede lines directly beneath it.
    # Archived notes keep `Status: implemented` (the gate's archived grammar);
    # only the folder and the `Archived:` line mark them as archived.
    header = []
    if args.status == "rejected":
        header.append(f"Status: rejected — {args.reason.strip()}")
    elif args.status == "archived":
        header.append("Status: implemented")
    else:
        header.append(f"Status: {args.status}")
    if args.status == "archived":
        header.append(f"Archived: {date.today():%Y-%m-%d}")
    if args.supersedes:
        header.append(f"Superseded-by: {args.supersedes}")
    elif args.partly:
        header.append(f"Partly-superseded-by: {args.partly}")
    text = text.replace("Status: implemented", "\n".join(header), 1)

    if args.partly:
        section = ("## Superseded\n\n<What still holds, and what `" + args.partly +
                   "` replaces.>\n\n")
        text = text.replace("## Alternatives considered", section + "## Alternatives considered", 1)

    # Proposal-era skeleton for proposed and rejected notes.
    if args.status in ("proposed", "rejected"):
        text = text.replace(
            "## Decision\n\n<What shipped and why this is the least surprising safe choice.>",
            "## Proposal\n\n<What you plan to change, future tense allowed.>")
        text = text.replace(
            "## Consequences\n\n<What this buys, costs, or makes impossible.>",
            "## Acceptance criteria\n\n<Observable state that means done.>\n\n"
            "## Risks\n\n<What could go wrong, and what the change gives up.>")

    # A rejected proposal never shipped, so it carries no Verification section.
    if args.status == "rejected":
        text = text.split("## Verification", 1)[0].rstrip() + "\n"

    if args.tests:
        bullets = "\n".join(f"- `{t}`" for t in args.tests)
        text = text.replace("- `tests/...::test_name`", bullets)
        text = text.replace("- `tests/...`", bullets)
        if bullets not in text and "## Verification" not in text:
            text = text.rstrip() + "\n\n## Verification\n\n" + bullets + "\n"

    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text, encoding="utf-8")
    print(f"created {target}")

    if args.cls == "bug-fix":
        print("reminder: `## Verification` must name a test that exists, and the `Proved:` "
              "line must record the red run you actually observed.")
    if args.partly or args.supersedes:
        print("reminder: verify the chain with "
              f"`verify-notes.py --notes-dir {args.notes_dir}`.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
