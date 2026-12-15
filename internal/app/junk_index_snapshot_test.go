package app

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func TestJunkRefreshPublishesAndUsesNewSnapshot(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "data")
	volume := diskindex.VolumeFromMountPoint(root)
	makeTree := func(size uint64) *diskindex.SizeTree {
		return diskindex.SizeTreeFromSnapshot(volume, []diskindex.TreeSnapshotEntry{{Path: path, Size: size}})
	}
	old, fresh := makeTree(1), makeTree(9)
	t.Run("scan", func(t *testing.T) {
		trees := prioritizeJunkIndex([]*diskindex.SizeTree{old}, fresh)
		plan := core.BeginJunkIndex(context.Background(), false, root, []diskindex.VolumeID{volume}, trees, nil, nil)
		got, ok := plan.Query.MeasurePath(context.Background(), path)
		if !ok || got.Size != 9 {
			t.Fatalf("scan used stale snapshot: %+v", got)
		}
	})
	t.Run("search", func(t *testing.T) {
		r, _ := testRoot(t)
		r.searchTrees[volume.Mount] = old
		r.rememberJunkIndex(fresh)
		if r.searchTrees[volume.Mount] != fresh {
			t.Fatal("search kept stale snapshot")
		}
	})
}

func TestWindowsJunkPlanRefreshesViaOwnerOverCachedSearchTrees(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	vol1, vol2 := diskindex.VolumeFromMountPoint(dir1), diskindex.VolumeFromMountPoint(dir2)
	p1 := filepath.Join(dir1, "cache")
	p2 := filepath.Join(dir2, "repo")
	old1 := diskindex.SizeTreeFromSnapshot(vol1, []diskindex.TreeSnapshotEntry{{Path: dir1, IsDir: true}, {Path: p1, Size: 1}})
	old2 := diskindex.SizeTreeFromSnapshot(vol2, []diskindex.TreeSnapshotEntry{{Path: dir2, IsDir: true}, {Path: p2, Size: 2}})
	fresh1 := diskindex.SizeTreeFromSnapshot(vol1, []diskindex.TreeSnapshotEntry{{Path: dir1, IsDir: true}, {Path: p1, Size: 99}})
	fresh2 := diskindex.SizeTreeFromSnapshot(vol2, []diskindex.TreeSnapshotEntry{{Path: dir2, IsDir: true}, {Path: p2, Size: 88}})
	targets := []core.ScanTarget{{Path: p1}}

	t.Run("elevated refreshes dominant and secondary volumes via owner.Load", func(t *testing.T) {
		r, _ := testRoot(t)
		r.searchTrees[vol1.Mount] = old1
		r.searchTrees[vol2.Mount] = old2
		owner := &stubDiskOwner{
			results: map[string]*diskindex.ScanResult{
				vol1.Mount: {Volume: vol1, Tree: fresh1, Stale: false},
				vol2.Mount: {Volume: vol2, Tree: fresh2, Stale: false},
			},
		}
		plan, acquired := prepareJunkIndexPlan(context.Background(), "windows", true, owner, dir1, []diskindex.VolumeID{vol1, vol2}, volumeIndexes(r), targets)
		if plan.Acquired != fresh1 {
			t.Fatalf("dominant volume did not refresh via owner.Load: got %p, want %p", plan.Acquired, fresh1)
		}
		got, ok := plan.Query.MeasurePath(context.Background(), p1)
		if !ok || got.Size != 99 {
			t.Fatalf("ScanFixed query used cached searchTree instead of refreshed USN tree: %+v", got)
		}
		rules, err := rules.CurrentRules()
		if err != nil {
			t.Fatal(err)
		}
		_ = plan.Discover(context.Background(), rules)
		if !slices.Contains(owner.loadCalls, vol1.Mount) || !slices.Contains(owner.loadCalls, vol2.Mount) {
			t.Fatalf("expected owner.Load for both volumes, got %v", owner.loadCalls)
		}
		gotAcquired := acquired()
		if !slices.Contains(gotAcquired, fresh1) || !slices.Contains(gotAcquired, fresh2) {
			t.Fatalf("acquired trees missing refreshed volumes: %d trees", len(gotAcquired))
		}
	})

	t.Run("elevated rejects Stale owner results without falling back to old searchTrees", func(t *testing.T) {
		r, _ := testRoot(t)
		r.searchTrees[vol1.Mount] = old1
		owner := &stubDiskOwner{
			results: map[string]*diskindex.ScanResult{
				vol1.Mount: {Volume: vol1, Tree: fresh1, Stale: true},
			},
		}
		plan, _ := prepareJunkIndexPlan(context.Background(), "windows", true, owner, dir1, []diskindex.VolumeID{vol1}, volumeIndexes(r), targets)
		if !slices.Equal(owner.loadCalls, []string{vol1.Mount}) {
			t.Fatalf("expected owner.Load call, got %v", owner.loadCalls)
		}
		if plan.Acquired != nil || plan.Query != nil {
			t.Fatalf("stale owner result or old searchTree leaked into Smart Clean plan: acquired=%v query=%v", plan.Acquired != nil, plan.Query != nil)
		}
	})

	t.Run("unelevated never calls owner.Load and ignores stale searchTrees", func(t *testing.T) {
		r, _ := testRoot(t)
		r.searchTrees[vol1.Mount] = old1
		r.searchTreeStale[vol1.Mount] = true
		owner := &stubDiskOwner{
			results: map[string]*diskindex.ScanResult{
				vol1.Mount: {Volume: vol1, Tree: fresh1, Stale: false},
			},
		}
		plan, _ := prepareJunkIndexPlan(context.Background(), "windows", false, owner, dir1, []diskindex.VolumeID{vol1}, volumeIndexes(r), targets)
		if len(owner.loadCalls) != 0 {
			t.Fatalf("unelevated Windows called owner.Load: %v", owner.loadCalls)
		}
		if plan.Acquired != nil || plan.Query != nil {
			t.Fatalf("unelevated stale tree leaked into Smart Clean plan: acquired=%v query=%v", plan.Acquired != nil, plan.Query != nil)
		}
	})
}

func TestJunkRefreshErrorDropsOnlyFailedMount(t *testing.T) {
	root, other := diskindex.VolumeFromMountPoint(t.TempDir()), diskindex.VolumeFromMountPoint(t.TempDir())
	old := diskindex.SizeTreeFromSnapshot(root, []diskindex.TreeSnapshotEntry{{Path: root.Mount, IsDir: true}})
	keep := diskindex.SizeTreeFromSnapshot(other, []diskindex.TreeSnapshotEntry{{Path: other.Mount, IsDir: true}})
	owner := &stubDiskOwner{errs: map[string]error{root.Mount: diskindex.ErrSourceUnavailable}}
	indexes, fresh := refreshJunkVolumeIndex(t.Context(), owner, root, []*diskindex.SizeTree{old, keep})
	if fresh != nil || !slices.Equal(indexes, []*diskindex.SizeTree{keep}) {
		t.Fatal("failed mount still supplies cached measurements")
	}
}
