package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

// 只有「勾选 + 报告没失败 + 路径确实不在了」三条同时成立才摘除。只看报告会把
// 「返回成功但文件还在」的条目从界面抹掉，失败的条目也会消失让人以为清掉了。
func TestDeclutterRowLeavesListOnlyWhenReallyGone(t *testing.T) {
	r, _ := testRoot(t)
	dir := t.TempDir()
	moved := filepath.Join(dir, "moved.txt")
	still := filepath.Join(dir, "still.txt")
	if err := os.WriteFile(still, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	r.declutter.Downloads = []core.DownloadItem{
		{Path: moved, Selected: true},
		{Path: still, Selected: true},
		{Path: moved},
	}
	r.applyDeclutterPrune(view.DeclutterDownloads, map[string]bool{moved: true}, map[string]bool{still: true})
	if len(r.declutter.Downloads) != 2 {
		t.Fatalf("rows left %d, want 2 (still on disk + unselected)", len(r.declutter.Downloads))
	}
}

// 清理后不再整页重扫：失败的条目留在原处，用户能看见并重试。整页重扫会把它们
// 当成新结果再列一遍，看起来就是「清理失败后清理项又出现一次」。
func TestPruneDeclutterKeepsFailedRows(t *testing.T) {
	r, queue := testRoot(t)
	dir := t.TempDir()
	moved := filepath.Join(dir, "moved.txt")
	still := filepath.Join(dir, "still.txt")
	if err := os.WriteFile(still, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	r.declutter.LargeFiles = []core.LargeFileItem{
		{Path: moved, Selected: true},
		{Path: still, Selected: true},
		{Path: filepath.Join(dir, "unselected.txt")},
	}
	r.pruneDeclutter(view.DeclutterLargeFiles, core.CleanReport{Failed: []cleaner.CleanFailure{{Path: still}}})
	// The stat check runs off the UI thread; its result arrives as a posted frame.
	dispatchNext(t, queue)
	if len(r.declutter.LargeFiles) != 2 {
		t.Fatalf("rows left %d, want 2 (failed + unselected)", len(r.declutter.LargeFiles))
	}
	if r.declutter.LargeFiles[0].Path != still {
		t.Fatalf("first row %q, want the failed row %q", r.declutter.LargeFiles[0].Path, still)
	}
}

func TestDeclutterIndexSelectionRejectsStaleAndReusesFreshSearchTrees(t *testing.T) {
	homeVolDir := t.TempDir()
	otherVolDir := t.TempDir()
	home := filepath.Join(homeVolDir, "alice")
	homeVol := diskindex.VolumeFromMountPoint(homeVolDir)
	otherVol := diskindex.VolumeFromMountPoint(otherVolDir)
	freshHome := diskindex.SizeTreeFromSnapshot(homeVol, []diskindex.TreeSnapshotEntry{
		{Path: homeVolDir, IsDir: true},
		{Path: home, IsDir: true},
	})
	staleHome := diskindex.SizeTreeFromSnapshot(homeVol, []diskindex.TreeSnapshotEntry{
		{Path: homeVolDir, IsDir: true},
		{Path: home, IsDir: true},
	})
	freshOther := diskindex.SizeTreeFromSnapshot(otherVol, []diskindex.TreeSnapshotEntry{
		{Path: otherVolDir, IsDir: true},
	})

	t.Run("rejects r.tree when r.treeStale is true and blocks Peek on same stale mount", func(t *testing.T) {
		r, _ := testRoot(t)
		r.tree = staleHome
		r.treeStale = true
		r.searchTrees[homeVol.Mount] = staleHome
		r.searchTreeStale[homeVol.Mount] = true
		r.disk.Volumes = []view.DiskPageVolume{{ID: homeVol}}
		r.diskOwner = &stubDiskOwner{
			peeked: map[string]*diskindex.ScanResult{
				homeVol.Mount: {Volume: homeVol, Tree: staleHome, Stale: false},
			},
		}
		tree, owner, vols, stale := r.snapshotDeclutterIndex(home)
		got := resolveDeclutterTree(home, tree, owner, vols, stale)
		if got != nil {
			t.Fatal("stale tree leaked into scanDeclutter")
		}
	})

	t.Run("reuses fresh searchTrees entry when r.tree is nil or points to another volume", func(t *testing.T) {
		r, _ := testRoot(t)
		r.diskOwner = nil
		r.searchTrees[homeVol.Mount] = freshHome
		tree, owner, vols, stale := r.snapshotDeclutterIndex(home)
		if got := resolveDeclutterTree(home, tree, owner, vols, stale); got != freshHome {
			t.Fatalf("did not reuse fresh searchTrees entry when r.tree==nil: got %p", got)
		}
		r.tree = freshOther
		r.treeStale = false
		tree, owner, vols, stale = r.snapshotDeclutterIndex(home)
		if got := resolveDeclutterTree(home, tree, owner, vols, stale); got != freshHome {
			t.Fatalf("did not pick matching searchTrees volume over unrelated r.tree: got %p", got)
		}
	})

	t.Run("falls back to fresh owner.Peek and rejects Stale Peek", func(t *testing.T) {
		r, _ := testRoot(t)
		r.disk.Volumes = []view.DiskPageVolume{{ID: homeVol}}
		owner := &stubDiskOwner{
			peeked: map[string]*diskindex.ScanResult{
				homeVol.Mount: {Volume: homeVol, Tree: freshHome, Stale: false},
			},
		}
		r.diskOwner = owner
		tree, o, vols, stale := r.snapshotDeclutterIndex(home)
		if got := resolveDeclutterTree(home, tree, o, vols, stale); got != freshHome {
			t.Fatalf("fresh owner.Peek was not used: got %p", got)
		}

		owner.mu.Lock()
		owner.peeked[homeVol.Mount] = &diskindex.ScanResult{Volume: homeVol, Tree: staleHome, Stale: true}
		owner.mu.Unlock()
		tree, o, vols, stale = r.snapshotDeclutterIndex(home)
		if got := resolveDeclutterTree(home, tree, o, vols, stale); got != nil {
			t.Fatal("stale owner.Peek leaked into scanDeclutter")
		}
		r.searchTrees[homeVol.Mount] = freshHome
		tree, o, vols, stale = r.snapshotDeclutterIndex(home)
		if got := resolveDeclutterTree(home, tree, o, vols, stale); got != nil {
			t.Fatal("old UI tree bypassed the owner's stale state")
		}
	})
}
