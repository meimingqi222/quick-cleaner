package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"os/exec"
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
	target.project = true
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
		{cleaner.SpotUnknown, false},
		{cleaner.SpotBudgetExceeded, true},
		{cleaner.SpotBusy, false},
		{cleaner.SpotClear, false},
	} {
		if got := recycleUnknownAttempt(tree, tc.occupancy); got != tc.want {
			t.Errorf("recycleUnknownAttempt(OpTree, %v) = %v, want %v", tc.occupancy, got, tc.want)
		}
	}
	permanent := tree
	permanent.Disposal = cleaner.Permanent
	if recycleUnknownAttempt(permanent, cleaner.SpotBudgetExceeded) {
		t.Error("permanent tree treated as recycle attempt")
	}
}

func TestSharedTempLockDoesNotExcludeRoot(t *testing.T) {
	root := t.TempDir()
	held := filepath.Join(root, "held")
	writeLeaf(t, held)
	writeLeaf(t, filepath.Join(root, "free"))
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := lockedCacheOwners
	defer func() { lockedCacheOwners = old }()
	lockedCacheOwners = func([]string) ([]platform.LockedTargetOwner, error) { t.Fatal("sampling shared root"); return nil, nil }
	for _, category := range []CategoryID{SystemTemp, UserTemp} {
		item := ScanItem{Path: root, Category: category, Operation: Operation{Kind: OpContents}, Disposal: cleaner.Permanent}
		if len(FindRunningApps([]ScanItem{item})) != 0 {
			t.Fatal("shared owner")
		}
	}
	target := leafFixtureTarget(t, root, Operation{Kind: OpContents})
	p := cleaner.NewCleanProgress(2, 0)
	CleanTargets([]CleanTarget{target}, p)
	if p.Snapshot().Files != 1 || p.Reasons()[held] != cleaner.FailInUse {
		t.Fatal(p.Snapshot(), p.Reasons())
	}
}

func TestDevBuildLockPreservesEntireDependencyTree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node_modules")
	held := filepath.Join(root, "pkg", "native.node")
	free := filepath.Join(root, "lib.js")
	writeLeaf(t, held)
	writeLeaf(t, free)
	target := leafFixtureTarget(t, root, Operation{Kind: OpTree})
	project := ScanItem{Category: DevBuild, Operation: target.Operation, Path: root, Disposal: target.Disposal, Identity: target.Identity}.CleanTarget()
	project.Rule = target.Rule
	project.Plans = target.Plans
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	p := cleaner.NewCleanProgress(2, 0)
	CleanTargets([]CleanTarget{target, project}, p)
	f.Close()
	if _, err := os.Stat(free); err != nil || p.Snapshot().Files != 0 || p.Reasons()[root] != cleaner.FailInUse {
		t.Fatal(err, p.Snapshot(), p.Reasons())
	}
	p = cleaner.NewCleanProgress(2, 0)
	CleanTargets([]CleanTarget{project}, p)
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("idle project remains: %v %v", err, p.Reasons())
	}
}

func TestDevBuildJunctionUnlinksOnlyProjectEntry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node_modules")
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "data.js")
	writeLeaf(t, sentinel)
	writeLeaf(t, filepath.Join(root, "lib.js"))
	link := filepath.Join(root, "linked-package")
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f, err := os.Open(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	target := leafFixtureTarget(t, root, Operation{Kind: OpTree})
	target.project = true
	p := cleaner.NewCleanProgress(0, 0)
	r := CleanTargets([]CleanTarget{target}, p)
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("project remained: %v %+v", err, r)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "cache bytes" {
		t.Fatal(err)
	}
}

func TestWindowsTempDefaultSelectionIsLimitedToStandardRoots(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	saved := processElevated
	t.Cleanup(func() { processElevated = saved })
	processElevated = func() bool { return true }
	system, user := t.TempDir(), t.TempDir()
	expected := map[string]bool{
		filepath.Join(system, "Temp"): true, user: true, filepath.Join(system, "SystemTemp"): false,
		filepath.Join(system, "SoftwareDistribution", "Download"): false,
	}
	for _, target := range RulePathTargets(snapshot, map[string]string{"user_temp": user, "system": system}, "windows") {
		if want, ok := expected[target.Path]; ok {
			if target.Operation.Kind != OpContents || target.Recommended != want {
				t.Errorf("%s recommended=%v operation=%v", target.Path, target.Recommended, target.Operation)
			}
			delete(expected, target.Path)
		}
	}
	if len(expected) != 0 {
		t.Fatal("missing temp rules", expected)
	}
}

func TestUnelevatedWindowsTempIsOfferedButNotPreselected(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	saved := processElevated
	t.Cleanup(func() { processElevated = saved })
	processElevated = func() bool { return false }
	system, user := t.TempDir(), t.TempDir()
	expected := map[string]bool{filepath.Join(system, "Temp"): false, user: true}
	for _, target := range RulePathTargets(snapshot, map[string]string{"user_temp": user, "system": system}, "windows") {
		if want, ok := expected[target.Path]; ok {
			if target.Recommended != want {
				t.Errorf("%s recommended=%v, want %v", target.Path, target.Recommended, want)
			}
			delete(expected, target.Path)
		}
	}
	if len(expected) != 0 {
		t.Fatal("temp rules must still be offered", expected)
	}
}
