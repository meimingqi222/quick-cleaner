//go:build darwin || linux

package diskindex

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type macIndexFixture struct {
	mu          sync.Mutex
	current     uint64
	changes     *IndexChanges
	replayError error
	scanError   error
	forbidFull  bool
	afterScanID uint64
	started     chan struct{}
	allowScan   <-chan struct{}
}

func (s *macIndexFixture) Current(VolumeID) (IndexWatermark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return IndexWatermark{Position: s.current}, nil
}
func (s *macIndexFixture) Changes(ctx context.Context, root string, since IndexWatermark, cache string) (*IndexChanges, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replayError != nil {
		return nil, s.replayError
	}
	if s.changes == nil {
		return &IndexChanges{Watermark: IndexWatermark{Position: s.current, Identity: since.Identity}}, nil
	}
	copy := *s.changes
	return &copy, nil
}
func (s *macIndexFixture) CanonicalPath(path string) string {
	return platform.CanonicalFSEventPath(path)
}
func (s *macIndexFixture) IgnoredPath(path, mount string) bool {
	return platform.DiskWalkIgnoredPath(path, mount)
}
func (s *macIndexFixture) Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error) {
	s.mu.Lock()
	err := s.scanError
	forbid := s.forbidFull && !few
	started, allow := s.started, s.allowScan
	s.mu.Unlock()
	if forbid {
		return ScanResult{}, errors.New("forbidden full rebuild")
	}
	if err != nil {
		return ScanResult{}, err
	}
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if allow != nil {
		select {
		case <-allow:
		case <-ctx.Done():
			return ScanResult{}, ctx.Err()
		}
	}
	var entries []TreeSnapshotEntry
	err = filepath.WalkDir(volume.Mount, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		var size uint64
		if info.Mode().IsRegular() {
			size = uint64(info.Sys().(*syscall.Stat_t).Blocks) * 512
		}
		entries = append(entries, TreeSnapshotEntry{Path: path, IsDir: info.IsDir(), Size: size, Mtime: uint64(max(int64(0), info.ModTime().Unix()))})
		return ctx.Err()
	})
	if err != nil {
		return ScanResult{}, err
	}
	scan := ScanResult{Volume: volume, Tree: SizeTreeFromSnapshot(volume, entries)}
	refreshDiskScanTotals(&scan)
	s.mu.Lock()
	if s.afterScanID != 0 {
		s.current = s.afterScanID
	}
	s.mu.Unlock()
	return scan, nil
}

func macIndexWrite(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, slices.Repeat([]byte{0x5a}, n), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMacDiskIndexCheckpointReplayAndSharedSnapshot(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	for _, rel := range []string{"direct.bin", "hot/sub/gone.bin", "hot/keep.bin", "hot-x/retain.bin", "deleted/d.bin"} {
		macIndexWrite(t, filepath.Join(root, rel), 4096)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := &macIndexFixture{current: 100, afterScanID: 120}
	owner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() { owner.Close(); flushMacIndex(t, owner) }()
	volume := VolumeFromMountPoint(root)
	original, err := owner.Load(ctx, volume)
	if err != nil {
		t.Fatal(err)
	}
	flushMacIndex(t, owner)
	loaded, err := cache.Load(volume)
	if err != nil || loaded.LastEventID != 100 || loaded.Scan.FileCount != 5 {
		t.Fatalf("full scan must save its pre-walk checkpoint: %+v, %v", loaded, err)
	}
	original = owner.Peek(volume)
	quiet, err := owner.Load(ctx, volume)
	if err != nil || quiet != original {
		t.Fatalf("unchanged views must share the same immutable tree: %p, %p, %v", original, quiet, err)
	}
	flushMacIndex(t, owner)
	loaded, err = cache.Load(volume)
	if err != nil || loaded.LastEventID != 120 {
		t.Fatalf("quiet replay must persist progress: %+v, %v", loaded, err)
	}
	if err := os.Remove(filepath.Join(root, "hot/sub/gone.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "deleted")); err != nil {
		t.Fatal(err)
	}
	macIndexWrite(t, filepath.Join(root, "hot/sub/new.bin"), 8192)
	macIndexWrite(t, filepath.Join(root, "direct.bin"), 12288)
	source.mu.Lock()
	source.current, source.afterScanID, source.forbidFull = 130, 0, true
	source.changes = &IndexChanges{
		Paths:      []string{root, filepath.Join(root, "direct.bin"), filepath.Join(root, "deleted"), filepath.Join(root, "hot-x")},
		MustRescan: []string{filepath.Join(root, "hot/sub"), filepath.Join(root, "hot")}, Watermark: IndexWatermark{Position: 130}, Incomplete: true,
	}
	source.mu.Unlock()
	updated, err := owner.Load(ctx, volume)
	if err != nil {
		t.Fatal(err)
	}
	if updated.FileCount != 4 || updated.Tree.CountUsedFiles() != 4 || updated == original {
		t.Fatalf("partial replay must update without duplicate roots: %+v", updated)
	}
	for _, rel := range []string{"hot/sub/new.bin", "hot-x/retain.bin", "direct.bin"} {
		if _, ok := updated.Tree.FindNodeByPath(filepath.Join(root, rel)); !ok {
			t.Fatalf("missing updated/preserved path %s", rel)
		}
	}
	for _, rel := range []string{"hot/sub/gone.bin", "deleted"} {
		if _, ok := updated.Tree.FindNodeByPath(filepath.Join(root, rel)); ok {
			t.Fatalf("deleted path resurrected: %s", rel)
		}
	}
	if _, ok := original.Tree.FindNodeByPath(filepath.Join(root, "hot/sub/gone.bin")); !ok || original.FileCount != 5 {
		t.Fatal("incremental publication mutated a reader's previous snapshot")
	}
	var want uint64
	if err := filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			want += uint64(info.Sys().(*syscall.Stat_t).Blocks) * 512
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if updated.TotalSize != want {
		t.Fatalf("allocated bytes after mixed file/directory changes: %d != %d", updated.TotalSize, want)
	}
	flushMacIndex(t, owner)
	loaded, err = cache.Load(volume)
	if err != nil || loaded.LastEventID != 130 || loaded.Scan.TotalSize != want || loaded.Scan.FileCount != 4 {
		t.Fatalf("replayed snapshot did not persist at delivered prefix: %+v, %v", loaded, err)
	}
}

func TestMacDiskIndexBackgroundNeverRebuilds(t *testing.T) {
	for _, failure := range []string{"unavailable", "wrapped", "root-rescan", "stale", "subtree-failure"} {
		t.Run(failure, func(t *testing.T) {
			root := diskCacheVolumeDir(t)
			macIndexWrite(t, filepath.Join(root, "sub/data"), 4096)
			cache, err := NewDiskIndexCache(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			source := &macIndexFixture{current: 10}
			owner := NewDiskIndexWithCache(context.Background(), cache, source)
			defer func() { owner.Close(); flushMacIndex(t, owner) }()
			if advanced, err := owner.Advance(context.Background()); err != nil || advanced {
				t.Fatalf("never-loaded index must remain idle: %v, %v", advanced, err)
			}
			volume := VolumeFromMountPoint(root)
			if _, err := owner.Load(context.Background(), volume); err != nil {
				t.Fatal(err)
			}
			source.forbidFull, source.current = true, 11
			source.changes = &IndexChanges{Watermark: IndexWatermark{Position: 11}}
			switch failure {
			case "unavailable":
				source.replayError = errors.New("no history")
			case "wrapped":
				source.changes.RequiresFullScan = true
			case "root-rescan":
				source.changes.MustRescan = []string{root}
			case "stale":
				source.current = 9
			case "subtree-failure":
				source.changes.Paths = []string{filepath.Join(root, "sub")}
				source.scanError = errors.New("unreadable subtree")
			}
			if advanced, err := owner.Advance(context.Background()); advanced || !errors.Is(err, ErrDiskIndexRebuildNeeded) {
				t.Fatalf("background must defer full scan: advanced=%v, error=%v", advanced, err)
			}
			flushMacIndex(t, owner)
			loaded, err := cache.Load(volume)
			if err != nil || loaded.LastEventID != 10 || loaded.Scan.FileCount != 1 {
				t.Fatalf("failed replay must leave durable snapshot and ID unchanged: %+v, %v", loaded, err)
			}
		})
	}
}

func TestMacDiskIndexCancellationAndNoBackgroundContention(t *testing.T) {
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := &macIndexFixture{current: 5, started: make(chan struct{}, 1), allowScan: make(chan struct{})}
	owner := NewDiskIndexWithCache(context.Background(), cache, source)
	root := t.TempDir()
	done := make(chan error, 1)
	go func() { _, err := owner.Load(context.Background(), VolumeFromMountPoint(root)); done <- err }()
	select {
	case <-source.started:
	case <-time.After(3 * time.Second):
		t.Fatal("scan did not begin")
	}
	if advanced, err := owner.Advance(context.Background()); advanced || err != nil {
		t.Fatalf("background must skip a busy user scan: %v, %v", advanced, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := owner.Load(ctx, VolumeFromMountPoint(root)); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting load must respect cancellation: %v", err)
	}
	owner.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("close did not cancel acquisition")
	}
	flushMacIndex(t, owner)
	if _, err := cache.Load(VolumeFromMountPoint(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled full scan must not publish: %v", err)
	}
	if _, err := owner.Load(context.Background(), VolumeFromMountPoint(root)); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed owner must stay closed: %v", err)
	}
}

func TestMacDiskIndexRawCoverageAndMetadataErrors(t *testing.T) {
	root := t.TempDir()
	cloud := filepath.Join(root, "cloud")
	if err := os.Mkdir(cloud, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := platform.MacWalkResult{Volume: VolumeFromMountPoint(root), Entries: []platform.MacWalkEntry{
		{Used: true, IsDir: true}, {Parent: 0, Name: "cloud", Used: true, IsDir: true},
		{Parent: 0, Name: "direct", Used: true, IsRegular: true, SizeKnown: true, Size: 8192, Mtime: 44},
	}, Incomplete: []platform.MacWalkCoverage{{Index: 1, Path: cloud, Reason: platform.MacWalkDataless}}}
	scan, err := BuildMacWalkScanResult(context.Background(), raw)
	if err != nil || scan.TotalSize != 8192 || scan.FileCount != 1 || scan.Tree.CoversSubtree(cloud) {
		t.Fatalf("raw coverage/allocated accounting lost: %+v, %v", scan, err)
	}
	source := &macIndexFixture{current: 2}
	updated, err := refreshDiskIndex(context.Background(), scan, &IndexChanges{MustRescan: []string{cloud}}, source)
	if err != nil || !updated.Tree.CoversSubtree(cloud) || scan.Tree.CoversSubtree(cloud) {
		t.Fatalf("materialized subtree must heal only the new snapshot's coverage: %+v, %v", updated, err)
	}
	invalid := filepath.Join(root, "invalid") + string([]byte{0}) + "name"
	updated, err = refreshDiskIndex(context.Background(), scan, &IndexChanges{Paths: []string{invalid}}, source)
	if err != nil || updated.TotalSize != 8192 || !reflect.DeepEqual(updated.Tree.blocked, []string{cloud, invalid}) {
		t.Fatalf("metadata failure must retain old data and unknown coverage: %+v, %v", updated, err)
	}
	// Component boundaries must not swallow a-x or rescan a/b twice.
	roots := coalesceDiskIndexRoots([]string{filepath.Join(root, "a", "b"), filepath.Join(root, "a-x"), filepath.Join(root, "a")})
	if len(roots) != 2 || !slices.Contains(roots, filepath.Join(root, "a")) || !slices.Contains(roots, filepath.Join(root, "a-x")) {
		t.Fatalf("component-wise root collapse: %v", roots)
	}
}

type readOnlyIndexSource struct{}

func (readOnlyIndexSource) Current(VolumeID) (IndexWatermark, error) {
	panic("cached lookup read events")
}
func (readOnlyIndexSource) Changes(context.Context, string, IndexWatermark, string) (*IndexChanges, error) {
	panic("cached lookup replayed events")
}
func (readOnlyIndexSource) Scan(context.Context, VolumeID, bool) (ScanResult, error) {
	panic("cached lookup started a scan")
}
func (readOnlyIndexSource) CanonicalPath(path string) string    { return filepath.Clean(path) }
func (readOnlyIndexSource) IgnoredPath(path, mount string) bool { return false }

func TestMacDiskIndexCachedNeverStartsOrReplaysScan(t *testing.T) {
	cache, volume, tree := diskCacheFixture(t)
	if _, err := cache.Save(volume, tree, 37); err != nil {
		t.Fatal(err)
	}
	owner := NewDiskIndexWithCache(context.Background(), cache, readOnlyIndexSource{})
	defer func() { owner.Close(); flushMacIndex(t, owner) }()
	if owner.Peek(volume) != nil {
		t.Fatal("peek must not load a cold cache")
	}
	first, err := owner.Cached(context.Background(), volume)
	if err != nil || first == nil || first.Tree == nil {
		t.Fatalf("existing snapshot not loaded: %v", err)
	}
	if owner.Peek(volume) != first {
		t.Fatal("peek missed the loaded snapshot")
	}
	entry := owner.volumeEntry(volume)
	entry.gate <- struct{}{}
	if owner.Peek(volume) != nil {
		t.Fatal("peek waited for a busy owner")
	}
	<-entry.gate
	second, err := owner.Cached(context.Background(), volume)
	if err != nil || second != first {
		t.Fatalf("snapshot was not reused: %v", err)
	}
	missing := NewDiskIndexWithCache(context.Background(), cache, readOnlyIndexSource{})
	defer missing.Close()
	if _, err := missing.Cached(context.Background(), VolumeFromMountPoint(filepath.Join(volume.Mount, "missing"))); err == nil {
		t.Fatal("missing index did not report fallback")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := owner.Cached(ctx, volume); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lookup: %v", err)
	}
}

func TestMacDiskIndexLargeEventIDGapReplaysDeliveredHistory(t *testing.T) {
	for _, background := range []bool{false, true} {
		for _, incomplete := range []bool{false, true} {
			name := "foreground"
			if background {
				name = "background"
			}
			if incomplete {
				name += "-prefix"
			}
			t.Run(name, func(t *testing.T) {
				root := diskCacheVolumeDir(t)
				macIndexWrite(t, filepath.Join(root, "old"), 4096)
				cache, err := NewDiskIndexCache(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				source := &macIndexFixture{current: 10}
				owner := NewDiskIndexWithCache(context.Background(), cache, source)
				defer owner.Close()
				v := VolumeFromMountPoint(root)
				original, err := owner.Load(context.Background(), v)
				if err != nil {
					t.Fatal(err)
				}
				flushMacIndex(t, owner)
				path := filepath.Join(root, "new")
				macIndexWrite(t, path, 8192)
				current := uint64(10_000_010)
				delivered := current
				if incomplete {
					delivered -= 5
				}
				source.mu.Lock()
				source.current, source.forbidFull = current, true
				source.changes = &IndexChanges{Paths: []string{path}, Watermark: IndexWatermark{Position: delivered}, Incomplete: incomplete, RawEventCount: 1}
				source.mu.Unlock()
				if background {
					if advanced, err := owner.Advance(context.Background()); err != nil || !advanced {
						t.Fatalf("large ID gap bypassed usable history: advanced=%t error=%v", advanced, err)
					}
				} else if _, err := owner.Load(context.Background(), v); err != nil {
					t.Fatal("large ID gap bypassed usable history", err)
				}
				flushMacIndex(t, owner)
				loaded, err := cache.Load(v)
				if err != nil || loaded.LastEventID != delivered || loaded.Scan.FileCount != 2 {
					t.Fatalf("delivered prefix not persisted: result=%+v error=%v", loaded, err)
				}
				if _, ok := original.Tree.FindNodeByPath(path); ok || original.FileCount != 1 {
					t.Fatal("replay changed original snapshot")
				}
			})
		}
	}
}

// A still-readable blocked directory earns one subtree rescan and its data
// comes back silently; EACCES gaps never enter the rescan set, and a gap whose
// directory was deleted since the scan heals via its nearest living ancestor
// instead of staying blocked forever.
func TestMacDiskIndexRetriesReadableGapOnceAndSkipsUnreadable(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	gap := filepath.Join(root, "gap")
	macIndexWrite(t, filepath.Join(gap, "data.bin"), 4096)
	denied := filepath.Join(root, "denied")
	macIndexWrite(t, denied, 4096)
	unreadable := os.Getuid() != 0
	if unreadable {
		if err := os.Chmod(denied, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(denied, 0o755)
	}
	living := filepath.Join(root, "living")
	macIndexWrite(t, filepath.Join(living, "keep.bin"), 4096)
	ghost := filepath.Join(living, "gone", "nested")
	volume := VolumeFromMountPoint(root)
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Seed the cache exactly like a session loading a snapshot written before
	// the gaps existed: retryableGaps reads them off the loaded coverage.
	seed := NewSizeTree(volume, []TreeIndexEntry{{Used: true, IsDir: true, Name: "/"}})
	seed.SetBlockedSubtrees([]string{gap, denied, ghost})
	if _, err := cache.Save(volume, seed, 10); err != nil {
		t.Fatal(err)
	}
	source := &macIndexFixture{current: 10}
	owner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() { owner.Close(); flushMacIndex(t, owner) }()
	loaded, err := owner.Load(ctx, volume)
	if err != nil {
		t.Fatal(err)
	}
	// Load itself replays against the seeded cache: the retry set is resolved
	// there, so readable and ghost-backed gaps are already gone; only the
	// unreadable one survives.
	gaps := loaded.Tree.BlockedSubtrees()
	if slices.Contains(gaps, gap) || slices.Contains(gaps, ghost) {
		t.Fatalf("reachable gaps must heal on retry: %v", gaps)
	}
	if unreadable && !slices.Contains(gaps, denied) {
		t.Fatalf("unreadable gap must stay marked: %v", gaps)
	}
	source.forbidFull, source.current = true, 11
	source.changes = &IndexChanges{Watermark: IndexWatermark{Position: 11}}
	if _, err := owner.Advance(ctx); err != nil {
		t.Fatal(err)
	}
	flushMacIndex(t, owner)
	updated := owner.Peek(volume)
	// A retried path is consumed: reblocking it must not rescan again.
	updated.Tree.SetBlockedSubtrees([]string{gap})
	source.started = make(chan struct{}, 8)
	if _, err := owner.Advance(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-source.started:
		t.Fatal("gap retried more than once")
	default:
	}
	if retry := owner.retryableGaps(ctx, owner.volumeEntry(volume), updated.Tree); len(retry) != 0 {
		t.Fatalf("already-retried path re-entered rescan set: %v", retry)
	}
	// A vanished gap under a living ancestor retries that ancestor (as the
	// seeded `ghost` case proved at Load). A gap whose only living ancestor
	// is the volume root gets no retry: nothing cheaper than a full rebuild
	// can clear it, and a blocked path under an un-selectable parent is
	// harmless — the parent itself isn't covered either way.
	dead := filepath.Join(root, "dead", "nested")
	updated.Tree.SetBlockedSubtrees([]string{dead})
	if retry := owner.retryableGaps(ctx, owner.volumeEntry(volume), updated.Tree); len(retry) != 0 {
		t.Fatalf("root-level ghost must not force a full rescan: %v", retry)
	}
}
