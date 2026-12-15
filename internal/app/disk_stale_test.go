package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

type stubDiskOwner struct {
	mu          sync.Mutex
	results     map[string]*diskindex.ScanResult
	errs        map[string]error
	cached      map[string]*diskindex.ScanResult
	peeked      map[string]*diskindex.ScanResult
	loadCalls   []string
	cachedCalls []string
	peekCalls   []string
}

func (s *stubDiskOwner) Close() {}

func (s *stubDiskOwner) Load(_ context.Context, v diskindex.VolumeID) (*diskindex.ScanResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadCalls = append(s.loadCalls, v.Mount)
	if err := s.errs[v.Mount]; err != nil {
		return nil, err
	}
	return s.results[v.Mount], nil
}

func (s *stubDiskOwner) Cached(_ context.Context, v diskindex.VolumeID) (*diskindex.ScanResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cachedCalls = append(s.cachedCalls, v.Mount)
	return s.cached[v.Mount], nil
}

func (s *stubDiskOwner) Peek(v diskindex.VolumeID) *diskindex.ScanResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peekCalls = append(s.peekCalls, v.Mount)
	return s.peeked[v.Mount]
}

func TestScanDiskStaleSetsFlagsAndDoesNotLeakToSmartClean(t *testing.T) {
	r, q := testRoot(t)
	r.settings.Language = core.English
	dir := t.TempDir()
	vol := diskindex.VolumeFromMountPoint(dir)
	staleTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: filepath.Join(dir, "cached.bin"), Size: 4096},
	})
	freshTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: filepath.Join(dir, "fresh.bin"), Size: 8192},
	})
	owner := &stubDiskOwner{
		results: map[string]*diskindex.ScanResult{
			vol.Mount: {Volume: vol, Tree: staleTree, TotalSize: 4096, FileCount: 1, Stale: true},
		},
	}
	r.diskOwner = owner
	r.disk.Volume = vol

	r.scanDisk()
	dispatchNext(t, q)

	if !r.disk.Loaded || !r.disk.Stale || !r.treeStale || !r.searchTreeStale[vol.Mount] || !r.search.Stale {
		t.Fatalf("stale flags not propagated: loaded=%v disk.Stale=%v treeStale=%v searchTreeStale=%v search.Stale=%v",
			r.disk.Loaded, r.disk.Stale, r.treeStale, r.searchTreeStale[vol.Mount], r.search.Stale)
	}
	if !strings.Contains(strings.ToLower(r.dashboard.StatusText), "index for") || !strings.Contains(strings.ToLower(r.dashboard.StatusText), "rescan to update") {
		t.Fatalf("stale scan pretended to be fresh: %q", r.dashboard.StatusText)
	}
	if got := volumeIndexes(r); len(got) != 0 {
		t.Fatalf("stale disk snapshot leaked into Smart Clean volumeIndexes: %d tree(s)", len(got))
	}
	if tree, err := acquireFreshVolumeIndex(context.Background(), owner, vol); err != nil || tree != nil {
		t.Fatalf("acquireFreshVolumeIndex accepted stale snapshot: tree=%v err=%v", tree, err)
	}

	// Refreshing with a fresh snapshot clears stale flags and re-enables index reuse.
	owner.mu.Lock()
	owner.results[vol.Mount] = &diskindex.ScanResult{Volume: vol, Tree: freshTree, TotalSize: 8192, FileCount: 1, Stale: false}
	owner.mu.Unlock()
	r.scanDisk()
	dispatchNext(t, q)

	if r.disk.Stale || r.treeStale || r.searchTreeStale[vol.Mount] || r.search.Stale {
		t.Fatalf("fresh scan did not clear stale flags: disk.Stale=%v treeStale=%v searchTreeStale=%v search.Stale=%v",
			r.disk.Stale, r.treeStale, r.searchTreeStale[vol.Mount], r.search.Stale)
	}
	if got := volumeIndexes(r); len(got) != 1 || got[0] != freshTree {
		t.Fatalf("fresh tree missing from volumeIndexes: %v", got)
	}

	// rememberJunkIndex clears stale state for its mount.
	r.searchTreeStale[vol.Mount] = true
	r.syncSearchStale()
	if !r.search.Stale {
		t.Fatal("precondition: expected search.Stale true")
	}
	r.rememberJunkIndex(freshTree)
	if r.searchTreeStale[vol.Mount] || r.search.Stale {
		t.Fatalf("rememberJunkIndex did not clear stale state: map=%v search.Stale=%v", r.searchTreeStale[vol.Mount], r.search.Stale)
	}
}

func TestScanDiskSourceUnavailableReportsLocalizedError(t *testing.T) {
	for _, lang := range []core.Language{core.English, core.Chinese} {
		t.Run(fmt.Sprintf("lang=%v", lang), func(t *testing.T) {
			r, q := testRoot(t)
			r.settings.Language = lang
			vol := diskindex.VolumeFromMountPoint(t.TempDir())
			r.disk.Volume = vol
			r.diskOwner = &stubDiskOwner{
				errs: map[string]error{
					vol.Mount: fmt.Errorf("usn open: %w", diskindex.ErrSourceUnavailable),
				},
			}
			r.scanDisk()
			dispatchNext(t, q)
			if r.disk.Loaded || r.disk.Error == "" {
				t.Fatalf("expected error without loaded tree: loaded=%v err=%q", r.disk.Loaded, r.disk.Error)
			}
			if strings.Contains(r.disk.Error, diskindex.ErrSourceUnavailable.Error()) {
				t.Fatalf("raw sentinel leaked into user-facing disk error: %q", r.disk.Error)
			}
			if lang == core.Chinese && !strings.Contains(r.dashboard.StatusText, "磁盘分析失败") {
				t.Fatalf("unexpected Chinese status: %q", r.dashboard.StatusText)
			}
			if lang == core.English && !strings.Contains(r.dashboard.StatusText, "Disk analysis failed") {
				t.Fatalf("unexpected English status: %q", r.dashboard.StatusText)
			}
		})
	}
}

func TestScanSearchStaleSourceUnavailableAndForceReplay(t *testing.T) {
	t.Run("stale cache makes search ready without leaking to junk", func(t *testing.T) {
		r, q := testRoot(t)
		r.settings.Language = core.English
		d1, d2 := t.TempDir(), t.TempDir()
		v1, v2 := diskindex.VolumeFromMountPoint(d1), diskindex.VolumeFromMountPoint(d2)
		t1 := diskindex.SizeTreeFromSnapshot(v1, []diskindex.TreeSnapshotEntry{
			{Path: d1, IsDir: true},
			{Path: filepath.Join(d1, "report.pdf"), Size: 1024},
		})
		owner := &stubDiskOwner{
			results: map[string]*diskindex.ScanResult{
				v1.Mount: {Volume: v1, Tree: t1, Stale: true},
			},
			errs: map[string]error{
				v2.Mount: fmt.Errorf("no cache: %w", diskindex.ErrSourceUnavailable),
			},
		}
		r.diskOwner = owner
		r.disk.Volumes = []view.DiskPageVolume{{ID: v1}, {ID: v2}}
		r.search.Query = "report"

		r.scanSearch(false)
		dispatchNext(t, q) // scanSearch finish
		dispatchNext(t, q) // debounced search results

		if !r.search.Ready || !r.search.Stale || !r.searchTreeStale[v1.Mount] {
			t.Fatalf("stale search state mismatch: ready=%v stale=%v map=%v", r.search.Ready, r.search.Stale, r.searchTreeStale)
		}
		if len(r.search.Results) != 1 || r.search.Results[0].Name != "report.pdf" {
			t.Fatalf("expected cached search hit, got %+v", r.search.Results)
		}
		if strings.Contains(r.dashboard.StatusText, "incomplete search index") {
			t.Fatalf("ErrSourceUnavailable produced raw failure status: %q", r.dashboard.StatusText)
		}
		if got := volumeIndexes(r); len(got) != 0 {
			t.Fatalf("stale search tree leaked into volumeIndexes: %d", len(got))
		}
	})

	t.Run("all ErrSourceUnavailable without cache reports clean admin message", func(t *testing.T) {
		r, q := testRoot(t)
		r.settings.Language = core.English
		v1 := diskindex.VolumeFromMountPoint(t.TempDir())
		r.diskOwner = &stubDiskOwner{
			errs: map[string]error{
				v1.Mount: fmt.Errorf("mft denied: %w", diskindex.ErrSourceUnavailable),
			},
		}
		r.disk.Volumes = []view.DiskPageVolume{{ID: v1}}

		r.scanSearch(false)
		dispatchNext(t, q)

		if r.search.Ready || r.search.Stale {
			t.Fatalf("unavailable search should not be ready: ready=%v stale=%v", r.search.Ready, r.search.Stale)
		}
		if strings.Contains(r.dashboard.StatusText, "incomplete search index") || !strings.Contains(strings.ToLower(r.dashboard.StatusText), "administrator privileges") {
			t.Fatalf("expected clean administrator privileges status, got %q", r.dashboard.StatusText)
		}
	})

	t.Run("force replay reloads through owner on every platform", func(t *testing.T) {
		r, q := testRoot(t)
		d1 := t.TempDir()
		v1 := diskindex.VolumeFromMountPoint(d1)
		oldTree := diskindex.SizeTreeFromSnapshot(v1, []diskindex.TreeSnapshotEntry{{Path: d1, IsDir: true}})
		newTree := diskindex.SizeTreeFromSnapshot(v1, []diskindex.TreeSnapshotEntry{
			{Path: d1, IsDir: true},
			{Path: filepath.Join(d1, "new.txt"), Size: 42},
		})
		owner := &stubDiskOwner{
			results: map[string]*diskindex.ScanResult{
				v1.Mount: {Volume: v1, Tree: newTree, Stale: false},
			},
		}
		r.diskOwner = owner
		r.disk.Volumes = []view.DiskPageVolume{{ID: v1}}
		r.searchTrees[v1.Mount] = oldTree
		r.searchTreeStale[v1.Mount] = true
		r.syncSearchStale()
		r.active = view.Search

		r.Scan()
		// With owner != nil, Scan() keeps existing trees during incremental reload.
		if r.searchTrees[v1.Mount] != oldTree {
			t.Fatal("Scan() wiped existing searchTrees even though diskOwner != nil")
		}
		dispatchNext(t, q)

		if !slices.Equal(owner.loadCalls, []string{v1.Mount}) {
			t.Fatalf("force replay did not call owner.Load: calls=%v", owner.loadCalls)
		}
		if r.searchTrees[v1.Mount] != newTree || r.search.Stale {
			t.Fatalf("force replay did not replace tree or clear stale: same=%v stale=%v", r.searchTrees[v1.Mount] == newTree, r.search.Stale)
		}
	})
}

func TestScanSizesMultiVolumeCachedAndAvailable(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	v1, v2 := diskindex.VolumeFromMountPoint(d1), diskindex.VolumeFromMountPoint(d2)
	rootVol := diskindex.VolumeFromMountPoint("/")
	existingV1 := diskindex.SizeTreeFromSnapshot(v1, []diskindex.TreeSnapshotEntry{{Path: d1, IsDir: true}})
	cachedV2 := diskindex.SizeTreeFromSnapshot(v2, []diskindex.TreeSnapshotEntry{{Path: d2, IsDir: true}})
	peekedV2 := diskindex.SizeTreeFromSnapshot(v2, []diskindex.TreeSnapshotEntry{{Path: d2, IsDir: true}})
	rootTree := diskindex.SizeTreeFromSnapshot(rootVol, []diskindex.TreeSnapshotEntry{{Path: rootVol.MountPoint(), IsDir: true}})

	owner := &stubDiskOwner{
		cached: map[string]*diskindex.ScanResult{
			v1.Mount:      {Volume: v1, Tree: existingV1},
			v2.Mount:      {Volume: v2, Tree: cachedV2},
			rootVol.Mount: {Volume: rootVol, Tree: rootTree},
		},
		peeked: map[string]*diskindex.ScanResult{
			v1.Mount:      {Volume: v1, Tree: existingV1},
			v2.Mount:      {Volume: v2, Tree: peekedV2},
			rootVol.Mount: {Volume: rootVol, Tree: rootTree},
		},
	}

	gotCached := collectCachedSizeTrees(context.Background(), owner, []*diskindex.SizeTree{existingV1}, []diskindex.VolumeID{v1, v2})
	if len(gotCached) != 2 || !slices.Contains(gotCached, existingV1) || !slices.Contains(gotCached, cachedV2) {
		t.Fatalf("collectCachedSizeTrees mismatch: %d trees", len(gotCached))
	}
	if !slices.Equal(owner.cachedCalls, []string{v2.Mount}) || len(owner.loadCalls) != 0 || len(owner.peekCalls) != 0 {
		t.Fatalf("expected Cached only for missing v2: cached=%v load=%v peek=%v", owner.cachedCalls, owner.loadCalls, owner.peekCalls)
	}

	owner.cachedCalls = nil
	gotAvailable := collectAvailableSizeTrees(owner, []*diskindex.SizeTree{existingV1}, []diskindex.VolumeID{v1, v2})
	if len(gotAvailable) != 2 || !slices.Contains(gotAvailable, existingV1) || !slices.Contains(gotAvailable, peekedV2) {
		t.Fatalf("collectAvailableSizeTrees mismatch: %d trees", len(gotAvailable))
	}
	if !slices.Equal(owner.peekCalls, []string{v2.Mount}) || len(owner.cachedCalls) != 0 || len(owner.loadCalls) != 0 {
		t.Fatalf("withAvailableSizes must only Peek missing volumes: peek=%v cached=%v load=%v", owner.peekCalls, owner.cachedCalls, owner.loadCalls)
	}

	// Empty volume list falls back to root mount "/".
	owner.peekCalls = nil
	gotFallback := collectAvailableSizeTrees(owner, nil, nil)
	if len(gotFallback) != 1 || gotFallback[0] != rootTree || !slices.Equal(owner.peekCalls, []string{rootVol.Mount}) {
		t.Fatalf("empty volume list did not fall back to '/': got=%d peekCalls=%v", len(gotFallback), owner.peekCalls)
	}
}

// P1-3: A bounded incremental replay that exited with Incomplete must be
// surfaced as stale in Disk Lens / Search and rejected by Smart Clean and
// Declutter so they fall back to live traversal.
func TestIncompleteReplayTreatedAsStaleAndRejectedByConsumers(t *testing.T) {
	r, q := testRoot(t)
	r.settings.Language = core.English
	dir := t.TempDir()
	vol := diskindex.VolumeFromMountPoint(dir)
	partialTree := diskindex.SizeTreeFromSnapshot(vol, []diskindex.TreeSnapshotEntry{
		{Path: dir, IsDir: true},
		{Path: filepath.Join(dir, "partial.bin"), Size: 1024},
	})
	owner := &stubDiskOwner{
		results: map[string]*diskindex.ScanResult{
			vol.Mount: {Volume: vol, Tree: partialTree, TotalSize: 1024, FileCount: 1, Incomplete: true},
		},
		peeked: map[string]*diskindex.ScanResult{
			vol.Mount: {Volume: vol, Tree: partialTree, TotalSize: 1024, FileCount: 1, Incomplete: true},
		},
	}
	r.diskOwner = owner
	r.disk.Volume = vol

	r.scanDisk()
	dispatchNext(t, q)

	if !r.disk.Stale || !r.treeStale || !r.searchTreeStale[vol.Mount] || !r.search.Stale {
		t.Fatalf("incomplete scan did not set stale flags: disk=%v tree=%v searchMap=%v search=%v",
			r.disk.Stale, r.treeStale, r.searchTreeStale[vol.Mount], r.search.Stale)
	}
	if !strings.Contains(strings.ToLower(r.dashboard.StatusText), "partially caught up") {
		t.Fatalf("unexpected status for incomplete scan: %q", r.dashboard.StatusText)
	}
	if got := volumeIndexes(r); len(got) != 0 {
		t.Fatalf("incomplete tree leaked into volumeIndexes: %d", len(got))
	}
	if tree, err := acquireFreshVolumeIndex(context.Background(), owner, vol); err != nil || tree != nil {
		t.Fatalf("acquireFreshVolumeIndex accepted incomplete snapshot: tree=%v err=%v", tree, err)
	}
	if tree := resolveDeclutterTree(filepath.Join(dir, "sub"), nil, owner, []diskindex.VolumeID{vol}, nil); tree != nil {
		t.Fatalf("resolveDeclutterTree accepted incomplete snapshot: %v", tree)
	}
}
