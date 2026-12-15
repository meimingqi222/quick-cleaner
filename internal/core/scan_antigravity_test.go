package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func sourceFixtureFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func ageTree(t *testing.T, root string, ts time.Time) {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		return os.Chtimes(path, ts, ts)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Set directory mtimes bottom-up so child updates don't advance parent mtime.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chtimes(dirs[i], ts, ts); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAntigravityTempTargetsSkipActiveAndRecentConversations(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	old := now.Add(-72 * time.Hour)
	recent := now.Add(-15 * time.Minute)

	cliRoot := filepath.Join(home, ".gemini", "antigravity-cli")
	backupRoot := filepath.Join(home, ".gemini", "antigravity-backup")

	idleID := "11111111-1111-1111-1111-111111111111"
	lockedID := "22222222-2222-2222-2222-222222222222"
	recentDBID := "33333333-3333-3333-3333-333333333333"
	recentWriteID := "44444444-4444-4444-4444-444444444444"
	emptyID := "55555555-5555-5555-5555-555555555555"

	// 1. Idle conversation with all 4 cleanable temp dirs + protected siblings.
	idleScratch := filepath.Join(cliRoot, "brain", idleID, "scratch")
	idleMedia := filepath.Join(cliRoot, "brain", idleID, ".tempmediaStorage")
	idleShots := filepath.Join(cliRoot, "brain", idleID, "browser_sandbox", "screenshots")
	idleRec := filepath.Join(cliRoot, "browser_recordings", idleID)
	sourceFixtureFile(t, filepath.Join(idleScratch, "DerivedData", "MyApp", "build.o"), "build")
	sourceFixtureFile(t, filepath.Join(idleMedia, "media_1.png"), "png")
	sourceFixtureFile(t, filepath.Join(idleShots, "step_1.png"), "shot")
	sourceFixtureFile(t, filepath.Join(idleRec, "frame.jpg"), "jpg")
	// Protected siblings that must never be targeted:
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", idleID, "plan.md"), "artifact")
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", idleID, ".system_generated", "logs", "transcript.jsonl"), "log")
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", idleID, ".user_uploaded", "upload.png"), "upload")
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", idleID, "browser_sandbox", "downloads", "report.pdf"), "pdf")
	sourceFixtureFile(t, filepath.Join(cliRoot, "conversations", idleID+".db"), "db")
	idleZeroWal := filepath.Join(cliRoot, "conversations", idleID+".db-wal")
	idleShm := filepath.Join(cliRoot, "conversations", idleID+".db-shm")
	sourceFixtureFile(t, idleZeroWal, "")
	sourceFixtureFile(t, idleShm, "shm-header")
	sourceFixtureFile(t, filepath.Join(cliRoot, "cache", "marketplaces", "marketplace.json"), "cache")
	sourceFixtureFile(t, filepath.Join(backupRoot, "brain", idleID, "scratch", "old.bin"), "backup")

	// 2. Locked conversation (presence/<id>.lock held, even with old mtimes).
	sourceFixtureFile(t, filepath.Join(cliRoot, "presence", lockedID+".lock"), "")
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", lockedID, "scratch", "DerivedData", "x.o"), "x")
	sourceFixtureFile(t, filepath.Join(cliRoot, "browser_recordings", lockedID, "f.jpg"), "f")

	// 3. Recently active conversation via conversations/<id>.db-wal.
	sourceFixtureFile(t, filepath.Join(cliRoot, "brain", recentDBID, "scratch", "DerivedData", "x.o"), "x")
	recentWal := filepath.Join(cliRoot, "conversations", recentDBID+".db-wal")
	sourceFixtureFile(t, recentWal, "wal")

	// 4. Recently written nested file inside scratch/DerivedData (outer dir aged).
	recentNested := filepath.Join(cliRoot, "brain", recentWriteID, "scratch", "DerivedData", "fresh.o")
	sourceFixtureFile(t, recentNested, "fresh")

	// 5. Idle conversation with empty scratch directory (should not be emitted).
	if err := os.MkdirAll(filepath.Join(cliRoot, "brain", emptyID, "scratch"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Age everything to 72h ago, then make the recent markers fresh.
	ageTree(t, filepath.Join(home, ".gemini"), old)
	// Read-only SQLite open touches -shm and a 0-byte -wal on idle conversations;
	// this must NOT suppress cleanup of genuinely old conversations.
	if err := os.Chtimes(idleZeroWal, recent, recent); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(idleShm, recent, recent); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(recentWal, recent, recent); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Dir(recentNested), recent, recent); err != nil {
		t.Fatal(err)
	}

	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	lockedPath := filepath.Join(cliRoot, "presence", lockedID+".lock")
	targets := antigravityTempTargetsWith(snapshot, home, now, 24*time.Hour, func(p string) bool {
		return p == lockedPath
	})

	var gotPaths []string
	byPath := map[string]ScanTarget{}
	for _, target := range targets {
		gotPaths = append(gotPaths, target.Path)
		byPath[target.Path] = target
		if target.Category != AiAgents || !target.Recommended {
			t.Fatalf("unexpected category/recommended for %s: %+v", target.Path, target)
		}
	}
	wantPaths := []string{idleScratch, idleMedia, idleShots, idleRec}
	slices.Sort(gotPaths)
	slices.Sort(wantPaths)
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("paths=%q\nwant=%q", gotPaths, wantPaths)
	}
	if byPath[idleScratch].Operation.Kind != OpContents ||
		byPath[idleMedia].Operation.Kind != OpContents ||
		byPath[idleShots].Operation.Kind != OpContents ||
		byPath[idleRec].Operation.Kind != OpTree {
		t.Fatalf("unexpected operations: %+v", byPath)
	}
}

func TestCleanTargetsRefusesAntigravityTempActivatedAfterScan(t *testing.T) {
	home := t.TempDir()
	old := time.Now().Add(-72 * time.Hour)
	convID := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	scratch := filepath.Join(root, "brain", convID, "scratch")
	payload := filepath.Join(scratch, "DerivedData", "artifact.o")
	sourceFixtureFile(t, payload, "compiled-output")
	ageTree(t, filepath.Join(home, ".gemini"), old)

	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	targets := antigravityTempTargets(snapshot, home)
	if len(targets) != 1 || targets[0].Path != scratch {
		t.Fatalf("expected single idle scratch target, got %+v", targets)
	}
	summaries := ScanFixed(context.Background(), targets, nil)
	var clean []CleanTarget
	for _, s := range summaries {
		for _, item := range s.Items {
			clean = append(clean, item.CleanTarget())
		}
	}
	if len(clean) != 1 {
		t.Fatalf("expected 1 frozen clean target, got %d", len(clean))
	}

	// Conversation resumes between scan and clean: WAL file updated now.
	sourceFixtureFile(t, filepath.Join(root, "conversations", convID+".db-wal"), "active-turn")

	progress := cleaner.NewCleanProgress(1, 0)
	report := CleanTargets(clean, progress)
	failed, skipped := progress.SplitFailures(report.Failed)
	if report.OK != 0 || len(failed) != 0 || len(skipped) != 1 || skipped[0].Path != scratch {
		t.Fatalf("active conversation temp was not refused with FailInUse: report=%+v failed=%+v skipped=%+v", report, failed, skipped)
	}
	if _, err := os.Stat(payload); err != nil {
		t.Fatalf("payload was deleted despite active conversation guard: %v", err)
	}
}
