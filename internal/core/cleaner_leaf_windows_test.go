package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"testing"
)

func leafFixtureTarget(t *testing.T, dir string, op Operation) CleanTarget {
	t.Helper()
	rules, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	target := ProviderTarget(rules, "engine", "cache_candidate", dir, SameText("cache"), UserCache, op, true)
	cats := ScanFixed(context.Background(), []ScanTarget{target}, nil)
	for _, cat := range cats {
		for _, item := range cat.Items {
			return item.CleanTarget()
		}
	}
	t.Fatalf("fixture scan found nothing: %+v", cats)
	return CleanTarget{}
}

func writeLeaf(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("cache bytes"), 0600); err != nil {
		t.Fatal(err)
	}
}

// One locked file used to forfeit the whole cache directory. Contents cleanup
// must delete everything else and report only the held leaf as a skip.
func TestContentsCleanupSkipsOnlyLockedLeaves(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	free := []string{filepath.Join(dir, "a.bin"), filepath.Join(dir, "b.bin"), filepath.Join(dir, "sub", "d.bin")}
	held := filepath.Join(dir, "sub", "c.bin")
	for _, path := range append(free, held) {
		writeLeaf(t, path)
	}
	target := leafFixtureTarget(t, dir, Operation{Kind: OpContents})
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	p := cleaner.NewCleanProgress(4, 0)
	report := CleanTargets([]CleanTarget{target}, p)

	for _, path := range free {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("unlocked leaf kept: %s (%v)", path, err)
		}
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("held leaf was deleted: %v", err)
	}
	if len(report.FailInfo) != 1 {
		t.Fatalf("fail info = %+v", report.FailInfo)
	}
	info := report.FailInfo[0]
	if info.Reason != cleaner.FailInUse || info.FailedLeaves == 0 || info.SkippedLeaves != info.FailedLeaves {
		t.Fatalf("locked leaf not reported as a pure skip: %+v", info)
	}
	if failed, _ := p.SplitFailures(report.Failed); len(failed) != 0 {
		t.Fatalf("locked leaf surfaced as a real failure: %+v", failed)
	}
	snap := p.Snapshot()
	if snap.Files != 3 || snap.Ignored != 1 || snap.Failed != 1 {
		t.Fatalf("progress files=%d ignored=%d failed=%d; want 3/1/1 (ancestors must not recount)", snap.Files, snap.Ignored, snap.Failed)
	}
}

// A real error next to a locked file must still surface as a failure.
func TestFailParentPrefersRealErrorsOverSkips(t *testing.T) {
	p := cleaner.NewCleanProgress(0, 0)
	p.Fail("/d/locked", cleaner.FailInUse)
	p.Fail("/d/denied", cleaner.FailAccessDenied)
	p.FailParent("/d", []string{"/d/locked", "/d/denied"})
	p.FailParent("/e", []string{"/d/locked"})
	failed, skipped := p.SplitFailures([]cleaner.CleanFailure{{Path: "/d"}, {Path: "/e"}})
	if len(failed) != 1 || failed[0].Path != "/d" || len(skipped) != 1 || skipped[0].Path != "/e" {
		t.Fatalf("failed=%v skipped=%v", failed, skipped)
	}
}

// Explicit arbitrary deletion (disk lens) is not a junk OpTree target: the
// user picked this exact folder and confirmed it, so permanent disposal goes
// leaf by leaf and only the held leaf (and its ancestors) stay.
func TestExplicitArbitraryPermanentTreeSkipsOnlyLockedLeaves(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "picked")
	free := []string{filepath.Join(dir, "a.bin"), filepath.Join(dir, "sub", "d.bin")}
	held := filepath.Join(dir, "sub", "c.bin")
	for _, path := range append(free, held) {
		writeLeaf(t, path)
	}
	target := CaptureArbitraryTarget(dir)
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	report := CleanArbitraryItemsLeafGated([]ArbitraryTarget{target}, cleaner.Permanent, cleaner.NewCleanProgress(0, 0))

	for _, path := range free {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("unlocked leaf kept: %s (%v)", path, err)
		}
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("held leaf was deleted: %v", err)
	}
	if report.OK != 0 {
		t.Fatalf("partly held tree reported fully deleted: %+v", report)
	}
}

// A tree past the 16384-entry occupancy probe budget used to dead-end as
// "unknown" forever; explicit permanent deletion must not consult that probe.
func TestExplicitArbitraryLargeTreeDeletesPastProbeBudget(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "large")
	// 170 dirs x 100 files = 17,000 leaves, over the probe budget.
	for d := 0; d < 170; d++ {
		sub := filepath.Join(dir, "sub"+string(rune('A'+d/26))+string(rune('A'+d%26)))
		for i := 0; i < 100; i++ {
			writeLeaf(t, filepath.Join(sub, "f"+string(rune('0'+i/10))+string(rune('0'+i%10))))
		}
	}
	target := CaptureArbitraryTarget(dir)
	p := cleaner.NewCleanProgress(0, 0)
	report := CleanArbitraryItemsLeafGated([]ArbitraryTarget{target}, cleaner.Permanent, p)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("large explicit tree survived (%v): %+v", err, report)
	}
	if got := p.Snapshot().Files; got != 17000 {
		t.Fatalf("deleted files = %d, want 17000", got)
	}
}

// Recycling stays a whole-tree Shell move: a lock the probe actually found
// still refuses the target instead of moving the unlocked leaves around it.
func TestExplicitArbitraryRecycleKeepsKnownLockGate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "picked")
	free := filepath.Join(dir, "a.bin")
	held := filepath.Join(dir, "held.bin")
	writeLeaf(t, free)
	writeLeaf(t, held)
	target := CaptureArbitraryTarget(dir)
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	report := CleanArbitraryItemsLeafGated([]ArbitraryTarget{target}, cleaner.RecycleBin, cleaner.NewCleanProgress(0, 0))

	for _, path := range []string{free, held} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("known-locked recycle moved %s: %v", path, err)
		}
	}
	if report.OK != 0 {
		t.Fatalf("known-locked recycle reported success: %+v", report)
	}
}

// Junk OpTree permanent targets are owner-gated by the caller (GUI/CLI
// exclude still-running owners), then deleted leaf by leaf: a held leaf
// stays and is reported as a pure skip instead of forfeiting the tree, and
// an over-budget tree no longer dead-ends as "unknown".
func TestTreePermanentCleanupSkipsOnlyLockedLeaves(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tree")
	free := filepath.Join(dir, "a.bin")
	held := filepath.Join(dir, "held.bin")
	writeLeaf(t, free)
	writeLeaf(t, held)
	target := leafFixtureTarget(t, dir, Operation{Kind: OpTree})
	if !leafOccupancyGate(target) {
		t.Fatal("owner-gated permanent tree not routed to per-leaf cleanup")
	}
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	report := CleanTargets([]CleanTarget{target}, cleaner.NewCleanProgress(2, 0))
	if _, err := os.Lstat(free); !os.IsNotExist(err) {
		t.Errorf("unlocked leaf kept: %s (%v)", free, err)
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("held leaf was deleted: %v", err)
	}
	if len(report.FailInfo) != 1 || report.FailInfo[0].Reason != cleaner.FailInUse ||
		report.FailInfo[0].FailedLeaves == 0 || report.FailInfo[0].SkippedLeaves != report.FailInfo[0].FailedLeaves {
		t.Fatalf("locked leaf not reported as a pure skip: %+v", report.FailInfo)
	}
}

func TestTreePermanentCleanupDeletesPastProbeBudget(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "large-tree")
	for d := 0; d < 170; d++ {
		sub := filepath.Join(dir, "sub"+string(rune('A'+d/26))+string(rune('A'+d%26)))
		for i := 0; i < 100; i++ {
			writeLeaf(t, filepath.Join(sub, "f"+string(rune('0'+i/10))+string(rune('0'+i%10))))
		}
	}
	target := leafFixtureTarget(t, dir, Operation{Kind: OpTree})
	p := cleaner.NewCleanProgress(0, 0)
	report := CleanTargets([]CleanTarget{target}, p)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("large junk tree survived (%v): %+v", err, report)
	}
	if got := p.Snapshot().Files; got != 17000 {
		t.Fatalf("deleted files = %d, want 17000", got)
	}
}

// Recycling an OpTree keeps its known-lock gate and never goes per-file; only
// the over-budget "unknown" verdict attempts the whole-tree move.
func TestTreeRecycleUnknownAttemptGate(t *testing.T) {
	tree := CleanTarget{Operation: Operation{Kind: OpTree}, Disposal: cleaner.RecycleBin}
	if leafOccupancyGate(tree) {
		t.Fatal("recycle tree routed to per-leaf cleanup")
	}
	for _, tc := range []struct {
		occupancy cleaner.SpotCheck
		want      bool
	}{
		{cleaner.SpotUnknown, true},
		{cleaner.SpotBusy, false},
		{cleaner.SpotClear, false},
	} {
		if got := recycleUnknownAttempt(tree, tc.occupancy); got != tc.want {
			t.Errorf("recycleUnknownAttempt(OpTree, %v) = %v, want %v", tc.occupancy, got, tc.want)
		}
	}
	permanent := tree
	permanent.Disposal = cleaner.Permanent
	if recycleUnknownAttempt(permanent, cleaner.SpotUnknown) {
		t.Error("permanent tree treated as recycle attempt")
	}
}
