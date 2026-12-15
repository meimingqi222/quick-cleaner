package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

// Deleting a file in the disk lens must prune the in-memory index, not
// rescan the volume and lose the position. The Rust reference does this
// through prune_deleted_from_mft.
func TestDiskDeletePrunesTreeAndKeepsPosition(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	live := filepath.Join(sub, "live.txt")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(sub, "gone.txt")
	vol := diskindex.VolumeFromMountPoint(dir)
	r, q := testRoot(t)
	r.tree = diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: sub, IsDir: true},
		{Path: gone, Size: 5},
		{Path: live, Size: 2},
	})
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.disk.Space = &view.DiskPageSpace{Total: 100, Free: 50}
	r.volumeSpace = func(diskindex.VolumeID) (uint64, uint64, bool) { return 100, 55, true }
	subIdx, ok := r.tree.FindNodeByPath(sub)
	if !ok {
		t.Fatal("fixture lacks sub")
	}
	r.currentNode = subIdx

	r.pruneDiskPaths([]string{gone, live}, diskindex.PruneProofUnknown)
	// The per-path stat runs on a worker; the index changes only when its
	// result is posted back.
	if _, found := r.tree.FindNodeByPath(gone); !found {
		t.Fatal("index pruned on the calling thread before the worker reported")
	}
	dispatchNext(t, q)
	if _, found := r.tree.FindNodeByPath(gone); found {
		t.Fatal("gone.txt stayed in the index")
	}
	if _, found := r.tree.FindNodeByPath(live); !found {
		t.Fatal("live.txt was pruned though it still exists on disk")
	}
	if r.currentNode != subIdx {
		t.Fatal("position moved after a partial delete")
	}
	if r.disk.UniqueSize != 2 {
		t.Fatalf("displayed indexed size = %d, want 2", r.disk.UniqueSize)
	}
	if r.disk.Space.Free != 55 {
		t.Fatalf("free space = %d, want 55", r.disk.Space.Free)
	}

	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	r.pruneDiskPaths([]string{sub}, diskindex.PruneProofUnknown)
	dispatchNext(t, q)
	if r.tree.Valid(subIdx) {
		t.Fatal("deleted directory stayed valid")
	}
	if r.currentNode != r.tree.Root() {
		t.Fatal("position did not fall back to the surviving ancestor")
	}
}

func TestDiskPruneKeepsDanglingSymlink(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "missing.dat"), link); err != nil {
		t.Skipf("symlink setup unavailable: %v", err)
	}
	vol := diskindex.VolumeFromMountPoint(dir)
	r.tree = diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: link}})
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.pruneDiskPaths([]string{link}, diskindex.PruneProofUnknown)
	dispatchNext(t, q)
	if _, found := r.tree.FindNodeByPath(link); !found {
		t.Fatal("prune removed a dangling symlink that still exists")
	}
}

// Pruning edits the tree that the file-search goroutine walks. Cancelling the
// search only signals it; the prune must wait until that reader has exited,
// and must not let a new search start before the edit is applied. The wait
// happens on the worker, never on the UI thread.
func TestDiskPruneWaitsForSearchReaderAndHoldsNewSearches(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone.txt")
	vol := diskindex.VolumeFromMountPoint(dir)
	r.tree = diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: gone, Size: 5}})
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.volumeSpace = func(diskindex.VolumeID) (uint64, uint64, bool) { return 0, 0, false }
	reader := make(chan struct{})
	searchCtx, _ := r.searchSlot.Begin(r.ctx)
	r.searchDone = reader

	r.pruneDiskPaths([]string{gone}, diskindex.PruneProofUnknown)
	if searchCtx.Err() == nil {
		t.Fatal("in-flight search was not cancelled before pruning")
	}
	r.setSearchQuery("gone")
	if r.searchDone != nil {
		t.Fatal("a new search started while the prune was pending")
	}
	select {
	case fn := <-q:
		fn()
		t.Fatal("prune was applied while the search reader was still running")
	case <-time.After(100 * time.Millisecond):
	}
	if _, found := r.tree.FindNodeByPath(gone); !found {
		t.Fatal("tree changed while the search reader was still running")
	}
	close(reader)
	dispatchNext(t, q)
	if _, found := r.tree.FindNodeByPath(gone); found {
		t.Fatal("prune never applied after the reader exited")
	}
	if r.searchDone == nil || !r.search.Searching {
		t.Fatal("held search query was not restarted after the prune")
	}
}

// A file moved to Trash leaves its path but still occupies the volume, so the
// free space cannot be inferred from pruned sizes. It is re-read from the
// system; when that fails, the old value stays.
func TestDiskPruneTakesFreeSpaceFromSystemNotFromPrunedSizes(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	moved := filepath.Join(dir, "moved-to-trash.txt")
	vol := diskindex.VolumeFromMountPoint(dir)
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.disk.Volumes = []view.DiskPageVolume{{ID: vol, Space: &view.DiskPageSpace{Total: 1000, Free: 200}}}
	for _, tc := range []struct {
		ok   bool
		want uint64
	}{{true, 230}, {false, 200}} {
		r.tree = diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: moved, Size: 100}})
		r.disk.Space = &view.DiskPageSpace{Total: 1000, Free: 200}
		ok := tc.ok
		r.volumeSpace = func(diskindex.VolumeID) (uint64, uint64, bool) { return 1000, 230, ok }
		r.pruneDiskPaths([]string{moved}, diskindex.PruneProofUnknown)
		dispatchNext(t, q)
		if _, found := r.tree.FindNodeByPath(moved); found {
			t.Fatal("moved path stayed in the index")
		}
		if r.disk.Space.Free != tc.want {
			t.Fatalf("system space ok=%v: free = %d, want %d (never 200+100)", tc.ok, r.disk.Space.Free, tc.want)
		}
	}
	if r.disk.Volumes[0].Space.Free != 230 {
		t.Fatalf("volume row free = %d, want the refreshed 230", r.disk.Volumes[0].Space.Free)
	}
}

// Typing again cancels search A and starts search B, but cancelling does not
// stop A at once. Waiting only for the newest search let the prune edit the
// tree while A was still walking it: every earlier reader must be done too.
func TestDiskPruneWaitsForEveryEarlierSearchReader(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone.txt")
	vol := diskindex.VolumeFromMountPoint(dir)
	r.tree = diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: gone, Size: 5}})
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.volumeSpace = func(diskindex.VolumeID) (uint64, uint64, bool) { return 0, 0, false }
	readerA := make(chan struct{})
	r.searchDone = readerA
	_, _ = r.searchSlot.Begin(r.ctx)
	r.setSearchQuery("query B") // cancels A, starts B; B leaves at once once cancelled

	r.pruneDiskPaths([]string{gone}, diskindex.PruneProofUnknown)
	select {
	case fn := <-q:
		fn()
		t.Fatal("prune was applied while the earlier search A was still running")
	case <-time.After(200 * time.Millisecond):
	}
	if _, found := r.tree.FindNodeByPath(gone); !found {
		t.Fatal("tree changed while the earlier search A was still running")
	}
	close(readerA)
	dispatchNext(t, q)
	if _, found := r.tree.FindNodeByPath(gone); found {
		t.Fatal("prune never applied after every reader exited")
	}
}

type rememberingDiskOwner struct {
	mu         sync.Mutex
	remembered []*diskindex.ScanResult
}

func (o *rememberingDiskOwner) Load(context.Context, diskindex.VolumeID) (*diskindex.ScanResult, error) {
	return nil, nil
}
func (o *rememberingDiskOwner) Close() {}
func (o *rememberingDiskOwner) Remember(_ context.Context, scan *diskindex.ScanResult) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.remembered = append(o.remembered, scan)
	return nil
}

// DiskIndex shares immutable SizeTree snapshots with background persistence and
// replay goroutines. applyDiskPrune must clone before removing subtrees, keep
// the original untouched under concurrent reads, publish the replacement via
// Remember, and preserve stale flags.
func TestApplyDiskPruneClonesSharedTreeRemembersAndKeepsStale(t *testing.T) {
	r, _ := testRoot(t)
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone.bin")
	kept := filepath.Join(dir, "kept.bin")
	vol := diskindex.VolumeFromMountPoint(dir)
	orig := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: gone, Size: 70},
		{Path: kept, Size: 30},
	})
	owner := &rememberingDiskOwner{}
	r.diskOwner = owner
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.disk.Stale = true
	r.tree = orig
	r.treeStale = true
	r.searchTrees[vol.Mount] = orig
	r.searchTreeStale[vol.Mount] = true

	// Simulate concurrent background readers (persistSnapshots / Advance) on orig.
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = orig.SizeOf(orig.Root())
					_ = orig.Children(orig.Root())
					_, _ = orig.FindNodeByPath(gone)
					_ = orig.SearchCancellable(context.Background(), "bin", 10)
				}
			}
		})
	}

	r.applyDiskPrune([]string{gone}, diskindex.PruneProofUnknown)
	close(stop)
	readers.Wait()

	if r.tree == orig {
		t.Fatal("applyDiskPrune mutated r.tree in place instead of cloning")
	}
	if _, found := orig.FindNodeByPath(gone); !found || orig.SizeOf(orig.Root()) != 100 {
		t.Fatalf("original shared snapshot was mutated: size=%d", orig.SizeOf(orig.Root()))
	}
	if _, found := r.tree.FindNodeByPath(gone); found || r.tree.SizeOf(r.tree.Root()) != 30 {
		t.Fatalf("pruned tree did not drop gone.bin: size=%d", r.tree.SizeOf(r.tree.Root()))
	}
	if r.searchTrees[vol.Mount] != r.tree {
		t.Fatal("searchTrees was not updated to the pruned clone")
	}
	if !r.treeStale || !r.disk.Stale || !r.searchTreeStale[vol.Mount] {
		t.Fatalf("prune cleared stale state: treeStale=%v disk.Stale=%v searchTreeStale=%v", r.treeStale, r.disk.Stale, r.searchTreeStale[vol.Mount])
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if len(owner.remembered) != 1 || owner.remembered[0].Tree != r.tree || owner.remembered[0].TotalSize != 30 || owner.remembered[0].FileCount != 1 || !owner.remembered[0].Stale {
		t.Fatalf("Remember not called with pruned clone preserving Stale: %+v", owner.remembered)
	}
}

// Smart Clean prunes confirmed-gone targets (both OpTree and bounded OpContents
// children) on its cleanup worker without mutating shared snapshots or spawning
// a second mutation job.
func TestPruneSnapshotsForCleanedTargetsClonesRemembersAndBoundsProbes(t *testing.T) {
	r, _ := testRoot(t)
	dir := t.TempDir()
	treeTarget := filepath.Join(dir, "build_out")
	contentsDir := filepath.Join(dir, "cache")
	goneChild := filepath.Join(contentsDir, "old.cache")
	liveChild := filepath.Join(contentsDir, "live.cache")
	if err := os.MkdirAll(contentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveChild, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	// treeTarget and goneChild are absent on disk; liveChild still exists.
	vol := diskindex.VolumeFromMountPoint(dir)
	orig := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: treeTarget, IsDir: true},
		{Path: filepath.Join(treeTarget, "artifact.o"), Size: 50},
		{Path: contentsDir, IsDir: true},
		{Path: goneChild, Size: 40},
		{Path: liveChild, Size: 10},
	})
	owner := &rememberingDiskOwner{}
	r.diskOwner = owner
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.tree = orig
	r.searchTrees[vol.Mount] = orig

	snapshots := r.snapshotLoadedTrees()
	pruned := pruneSnapshotsForCleanedTargets(context.Background(), nil, owner, []core.CleanTarget{
		{Path: treeTarget, Operation: core.Operation{Kind: core.OpTree}},
		{Path: contentsDir, Operation: core.Operation{Kind: core.OpContents}},
		{Path: "docker://build-cache", Operation: core.Operation{Kind: core.OpTree}},
	}, snapshots)
	// Worker prepared pruned clones without touching Root UI state yet.
	if r.tree != orig {
		t.Fatal("worker mutated Root tree before UI apply")
	}
	r.applyPrunedTreeMap(pruned)

	if r.tree == orig {
		t.Fatal("applyPrunedTreeMap mutated original tree in place")
	}
	if _, found := orig.FindNodeByPath(treeTarget); !found {
		t.Fatal("original shared tree lost treeTarget")
	}
	if _, found := r.tree.FindNodeByPath(treeTarget); found {
		t.Fatal("removed OpTree target stayed in Disk Lens tree")
	}
	if _, found := r.tree.FindNodeByPath(goneChild); found {
		t.Fatal("removed OpContents child stayed in Disk Lens tree")
	}
	if _, found := r.tree.FindNodeByPath(liveChild); !found {
		t.Fatal("surviving OpContents child was pruned")
	}
	if r.searchTrees[vol.Mount] != r.tree {
		t.Fatal("searchTrees was not updated after junk clean prune")
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if len(owner.remembered) != 1 || owner.remembered[0].Tree != r.tree || owner.remembered[0].TotalSize != 10 || owner.remembered[0].Stale {
		t.Fatalf("Remember mismatch after junk clean prune: %+v", owner.remembered)
	}

	// Verify OpContents direct-child probing honors maxCleanedContentChildStats.
	prevLimit := maxCleanedContentChildStats
	maxCleanedContentChildStats = 1
	t.Cleanup(func() { maxCleanedContentChildStats = prevLimit })
	gone2 := filepath.Join(contentsDir, "extra1.cache")
	gone3 := filepath.Join(contentsDir, "extra2.cache")
	boundedTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: contentsDir, IsDir: true},
		{Path: gone2, Size: 5},
		{Path: gone3, Size: 6},
	})
	gone := collectGoneCleanedPaths(context.Background(), nil, []core.CleanTarget{
		{Path: contentsDir, Operation: core.Operation{Kind: core.OpContents}},
	}, []loadedTreeSnapshot{{orig: boundedTree}})
	if len(gone) != 1 {
		t.Fatalf("OpContents child probe ignored bound: got %d gone paths, want 1", len(gone))
	}
}

type pruningDiskOwner struct {
	mu      sync.Mutex
	latest  *diskindex.ScanResult
	pruned  int
	remWarn int
}

func (o *pruningDiskOwner) Load(context.Context, diskindex.VolumeID) (*diskindex.ScanResult, error) {
	return o.latest, nil
}
func (o *pruningDiskOwner) Close() {}
func (o *pruningDiskOwner) Remember(context.Context, *diskindex.ScanResult) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.remWarn++
	return nil
}
func (o *pruningDiskOwner) PrunePaths(_ context.Context, _ diskindex.VolumeID, gone []string, proof diskindex.PruneProof) (*diskindex.ScanResult, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pruned++
	updated, _ := o.latest.PruneGonePaths(gone, diskindex.PruneProofUnknown)
	if updated == o.latest {
		return o.latest, false, nil
	}
	o.latest = updated
	return o.latest, true, nil
}

// P1-1: When DiskIndex has advanced in the background with a newer file X,
// pruning Y from an older UI snapshot must use PrunePaths on the latest owner
// snapshot instead of overwriting DiskIndex via Remember.
func TestPruneDiskPathsUsesPrunePathsAndPreservesNewerOwnerSnapshot(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	vol := diskindex.VolumeFromMountPoint(dir)
	gone := filepath.Join(dir, "gone.bin")
	bgNew := filepath.Join(dir, "bg-new.bin")
	if err := os.WriteFile(bgNew, make([]byte, 50), 0o644); err != nil {
		t.Fatal(err)
	}
	uiOld := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: gone, Size: 70},
	})
	ownerNew := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: gone, Size: 70},
		{Path: bgNew, Size: 50},
	})
	owner := &pruningDiskOwner{
		latest: &diskindex.ScanResult{Volume: vol, Tree: ownerNew, TotalSize: 120, FileCount: 2},
	}
	r.diskOwner = owner
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.tree = uiOld
	r.searchTrees[vol.Mount] = uiOld

	r.pruneDiskPaths([]string{gone}, diskindex.PruneProofUnknown)
	dispatchNext(t, q)

	if owner.remWarn != 0 || owner.pruned != 1 {
		t.Fatalf("expected PrunePaths=1 Remember=0, got pruned=%d remember=%d", owner.pruned, owner.remWarn)
	}
	if _, ok := r.tree.FindNodeByPath(gone); ok {
		t.Fatal("gone.bin stayed in r.tree")
	}
	if _, ok := r.tree.FindNodeByPath(bgNew); !ok {
		t.Fatal("UI tree lost background-replayed bg-new.bin")
	}
	if _, ok := owner.latest.Tree.FindNodeByPath(bgNew); !ok {
		t.Fatal("owner snapshot lost bg-new.bin")
	}
}

type hookableDiskOwner struct {
	hook func(diskindex.VolumeID, *diskindex.SizeTree, *diskindex.SizeTree)
}

func (o *hookableDiskOwner) Load(context.Context, diskindex.VolumeID) (*diskindex.ScanResult, error) {
	return nil, nil
}
func (o *hookableDiskOwner) Close() {}
func (o *hookableDiskOwner) SetRebindHook(fn func(diskindex.VolumeID, *diskindex.SizeTree, *diskindex.SizeTree)) {
	o.hook = fn
}

func TestSwapReboundTreeReplacesHeapTreeAndPreservesPath(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	sub := filepath.Join(dir, "projects")
	leaf := filepath.Join(sub, "app.bin")
	vol := diskindex.VolumeFromMountPoint(dir)

	// Build two trees with different slot ordering for "projects" to verify
	// path-based re-anchoring of r.currentNode after v7 compaction rebind.
	heapTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: sub, IsDir: true},
		{Path: leaf, Size: 512},
	})
	reboundTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: filepath.Join(dir, "aaa-extra.bin"), Size: 10},
		{Path: sub, IsDir: true},
		{Path: leaf, Size: 512},
	})

	owner := &hookableDiskOwner{}
	r.attachDiskOwner(owner)
	r.disk.Volume = vol
	r.disk.Loaded = true
	r.tree = heapTree
	r.searchTrees[vol.Mount] = heapTree
	subIdx, ok := heapTree.FindNodeByPath(sub)
	if !ok {
		t.Fatal("projects dir missing from heapTree")
	}
	r.currentNode = subIdx
	r.rebuildDisk()

	if owner.hook == nil {
		t.Fatal("attachDiskOwner did not register rebind hook")
	}
	owner.hook(vol, heapTree, reboundTree)
	dispatchNext(t, q)

	if r.tree != reboundTree || r.searchTrees[vol.Mount] != reboundTree {
		t.Fatal("rebind hook did not swap r.tree and r.searchTrees to reboundTree")
	}
	wantSubIdx, _ := reboundTree.FindNodeByPath(sub)
	if r.currentNode != wantSubIdx || r.disk.CurrentPath != sub {
		t.Fatalf("currentNode not re-anchored after rebind: node=%d (want %d) path=%q", r.currentNode, wantSubIdx, r.disk.CurrentPath)
	}
	if len(r.disk.Rows) != 1 || r.disk.Rows[0].Path != leaf {
		t.Fatalf("disk rows not rebuilt after rebind: %+v", r.disk.Rows)
	}
}

func TestDiskPruneRestoresDirectoryAcrossSlotReordering(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	vol := diskindex.VolumeFromMountPoint(dir)
	sub, gone := filepath.Join(dir, "projects"), filepath.Join(dir, "gone.bin")
	entries := []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: sub, IsDir: true}, {Path: gone, Size: 1}}
	old := diskindex.SizeTreeFromSnapshot(vol, entries)
	newer := diskindex.SizeTreeFromSnapshot(vol, append([]diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: filepath.Join(dir, "aaa"), IsDir: true}}, entries[1:]...))
	r.tree, r.disk.Volume, r.disk.Loaded = old, vol, true
	r.currentNode, _ = old.FindNodeByPath(sub)
	r.searchTrees[vol.Mount] = old
	r.diskOwner = &pruningDiskOwner{latest: &diskindex.ScanResult{Volume: vol, Tree: newer}}
	r.pruneDiskPaths([]string{gone}, diskindex.PruneProofUnknown)
	dispatchNext(t, q)
	if got := r.tree.PathOf(r.currentNode); got != sub {
		t.Fatalf("directory after prune = %q, want projects", filepath.Base(got))
	}
}

func TestDiskIgnoresMappedTreeFromDifferentScan(t *testing.T) {
	mount, err := os.MkdirTemp("", "qc-vol-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(mount) })
	vol := diskindex.VolumeFromMountPoint(mount)
	original := diskindex.NewSizeTree(vol, nil)
	other := diskindex.NewSizeTree(vol, []diskindex.TreeIndexEntry{{IsDir: true, Used: true}, {Parent: 0, Name: "new", Size: 3, Used: true}})
	cache, err := diskindex.NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Save(vol, other, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := testRoot(t)
	r.diskOwner = &stubDiskOwner{peeked: map[string]*diskindex.ScanResult{vol.Mount: &loaded.Scan}}
	if got := r.preferMappedTree(vol, original, false); got != original {
		t.Fatal("adopted unrelated scan using original totals")
	}
}
