package diskindex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type testVolumeSourceState struct {
	watermark  IndexWatermark
	changes    *IndexChanges
	currentErr error
	changesErr error
	scanErr    error
	forbidFull bool
	ntfs       bool
	started    chan struct{}
	allowScan  <-chan struct{}
	fullScans  int
	subScans   int
}

type multiVolumeTestSource struct {
	mu      sync.Mutex
	volumes map[string]*testVolumeSourceState
}

func newMultiVolumeTestSource() *multiVolumeTestSource {
	return &multiVolumeTestSource{volumes: make(map[string]*testVolumeSourceState)}
}

func (s *multiVolumeTestSource) set(mount string, st *testVolumeSourceState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.volumes[diskIndexPathKey(mount)] = st
}

func (s *multiVolumeTestSource) stateFor(mount string) *testVolumeSourceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := diskIndexPathKey(mount)
	if st, ok := s.volumes[key]; ok {
		return st
	}
	for rootKey, st := range s.volumes {
		if pathWithin(key, rootKey) {
			return st
		}
	}
	return &testVolumeSourceState{}
}

func (s *multiVolumeTestSource) Current(volume VolumeID) (IndexWatermark, error) {
	st := s.stateFor(volume.Mount)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.currentErr != nil {
		return IndexWatermark{}, st.currentErr
	}
	return st.watermark, nil
}

func (s *multiVolumeTestSource) Changes(ctx context.Context, mount string, since IndexWatermark, _ string) (*IndexChanges, error) {
	st := s.stateFor(mount)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.changesErr != nil {
		return nil, st.changesErr
	}
	if st.changes == nil {
		return &IndexChanges{Watermark: st.watermark}, nil
	}
	cp := *st.changes
	return &cp, nil
}

func (s *multiVolumeTestSource) Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error) {
	st := s.stateFor(volume.Mount)
	s.mu.Lock()
	err := st.scanErr
	forbid := st.forbidFull && !few
	ntfs := st.ntfs
	started, allow := st.started, st.allowScan
	if few {
		st.subScans++
	} else {
		st.fullScans++
	}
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
	err = filepath.WalkDir(volume.Mount, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		var size uint64
		if info.Mode().IsRegular() {
			size = platform.AllocatedFileSize(info)
		}
		entries = append(entries, TreeSnapshotEntry{
			Path:  path,
			IsDir: info.IsDir(),
			Size:  size,
			Mtime: uint64(max(int64(0), info.ModTime().Unix())),
		})
		return ctx.Err()
	})
	if err != nil {
		return ScanResult{}, err
	}
	tree := SizeTreeFromSnapshot(volume, entries)
	tree.ntfs = ntfs
	scan := ScanResult{Volume: volume, Tree: tree}
	refreshDiskScanTotals(&scan)
	return scan, nil
}

func (s *multiVolumeTestSource) CanonicalPath(path string) string {
	return filepath.Clean(path)
}

func (s *multiVolumeTestSource) IgnoredPath(path, mount string) bool {
	return false
}

func writeTestFile(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, slices.Repeat([]byte{0x42}, n), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiskIndexMultiVolumeIsolationAndConcurrency(t *testing.T) {
	ctx := context.Background()
	rootA := diskCacheVolumeDir(t)
	rootB := diskCacheVolumeDir(t)
	writeTestFile(t, filepath.Join(rootA, "a.bin"), 1024)
	writeTestFile(t, filepath.Join(rootB, "b.bin"), 2048)

	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volA := VolumeFromMountPoint(rootA)
	volB := VolumeFromMountPoint(rootB)

	startedA := make(chan struct{}, 1)
	allowA := make(chan struct{})
	source := newMultiVolumeTestSource()
	source.set(rootA, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 10, Identity: 101},
		started:   startedA,
		allowScan: allowA,
		ntfs:      true,
	})
	source.set(rootB, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 20, Identity: 202},
	})

	owner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() {
		owner.Close()
		_ = owner.Flush(context.Background())
	}()

	// Load volA in the background and hold it mid-scan.
	doneA := make(chan struct {
		scan *ScanResult
		err  error
	}, 1)
	go func() {
		scan, err := owner.Load(ctx, volA)
		doneA <- struct {
			scan *ScanResult
			err  error
		}{scan, err}
	}()
	select {
	case <-startedA:
	case <-time.After(3 * time.Second):
		t.Fatal("volA scan did not start")
	}

	// volB must load, peek, cached, and advance without waiting for volA.
	scanB, err := owner.Load(ctx, volB)
	if err != nil || scanB.FileCount != 1 {
		t.Fatalf("volB blocked or failed while volA busy: %+v %v", scanB, err)
	}
	if owner.Peek(volA) != nil {
		t.Fatal("Peek on busy volA must not block or return partial data")
	}
	if owner.Peek(volB) != scanB {
		t.Fatal("Peek on volB missed loaded snapshot")
	}

	// Advance must skip busy volA while advancing idle volB.
	writeTestFile(t, filepath.Join(rootB, "b2.bin"), 512)
	source.mu.Lock()
	stB := source.volumes[diskIndexPathKey(rootB)]
	stB.watermark = IndexWatermark{Position: 25, Identity: 202}
	stB.forbidFull = true
	stB.changes = &IndexChanges{
		Paths:     []string{filepath.Join(rootB, "b2.bin")},
		Watermark: IndexWatermark{Position: 25, Identity: 202},
	}
	source.mu.Unlock()

	advanced, err := owner.Advance(ctx)
	if err != nil || !advanced {
		t.Fatalf("Advance failed to skip busy volA and advance volB: advanced=%v err=%v", advanced, err)
	}
	if peekB := owner.Peek(volB); peekB == nil || peekB.FileCount != 2 {
		t.Fatalf("volB was not updated by Advance: %+v", peekB)
	}

	// Release volA and confirm neither volume evicted the other.
	close(allowA)
	resA := <-doneA
	if resA.err != nil || resA.scan == nil || resA.scan.FileCount != 1 || !resA.scan.Tree.ntfs {
		t.Fatalf("volA load failed: %+v %v", resA.scan, resA.err)
	}
	if owner.Peek(volA) != resA.scan {
		t.Fatal("volA snapshot missing after completion")
	}
	if peekB := owner.Peek(volB); peekB == nil || peekB.FileCount != 2 {
		t.Fatal("volA completion evicted volB")
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	loadedA, err := cache.Load(volA)
	if err != nil || loadedA.Watermark() != (IndexWatermark{Position: 10, Identity: 101}) || !loadedA.Scan.Tree.ntfs {
		t.Fatalf("volA persisted state wrong: %+v %v", loadedA, err)
	}
	loadedB, err := cache.Load(volB)
	if err != nil || loadedB.Watermark() != (IndexWatermark{Position: 25, Identity: 202}) || loadedB.Scan.Tree.ntfs {
		t.Fatalf("volB persisted state wrong: %+v %v", loadedB, err)
	}

	// Remember on volA does not evict volB.
	customA := *resA.scan
	customA.Tree = resA.scan.Tree.Clone()
	if err := owner.Remember(ctx, &customA); err != nil {
		t.Fatal(err)
	}
	if owner.Peek(volA) != &customA {
		t.Fatal("Remember did not update volA")
	}
	if peekB := owner.Peek(volB); peekB == nil || peekB.FileCount != 2 {
		t.Fatal("Remember on volA evicted volB")
	}
}

func TestDiskIndexSourceUnavailableFallbackAndError(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	writeTestFile(t, filepath.Join(root, "keep.bin"), 4096)
	vol := VolumeFromMountPoint(root)

	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: No cache + ErrSourceUnavailable on Current -> returns ErrSourceUnavailable.
	source := newMultiVolumeTestSource()
	source.set(root, &testVolumeSourceState{currentErr: ErrSourceUnavailable})
	owner := NewDiskIndexWithCache(ctx, cache, source)
	defer owner.Close()
	if _, err := owner.Load(ctx, vol); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("expected ErrSourceUnavailable with no cache, got %v", err)
	}

	// Case 2: No cache + ErrSourceUnavailable on Scan -> returns ErrSourceUnavailable.
	source.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 10, Identity: 7},
		scanErr:   ErrSourceUnavailable,
	})
	if _, err := owner.Load(ctx, vol); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("expected ErrSourceUnavailable from Scan with no cache, got %v", err)
	}

	// Populate a valid snapshot (both in memory and on disk).
	source.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 10, Identity: 7},
		ntfs:      true,
	})
	fresh, err := owner.Load(ctx, vol)
	if err != nil || fresh.Stale {
		t.Fatalf("initial load failed: %+v %v", fresh, err)
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	cached := owner.Peek(vol)
	if cached == nil || cached.Stale {
		t.Fatalf("expected non-stale rebound cached snapshot, got %+v", cached)
	}

	// Case 3: Memory cache exists + Current/Changes/subtree-Scan/rebuild-Scan return ErrSourceUnavailable.
	for _, tc := range []struct {
		name  string
		setup func(*testVolumeSourceState)
	}{
		{"current-unavailable", func(st *testVolumeSourceState) {
			st.currentErr = ErrSourceUnavailable
		}},
		{"changes-unavailable", func(st *testVolumeSourceState) {
			st.changesErr = ErrSourceUnavailable
		}},
		{"subtree-scan-unavailable", func(st *testVolumeSourceState) {
			sub := filepath.Join(root, "sub")
			writeTestFile(t, filepath.Join(sub, "f.bin"), 10)
			st.watermark = IndexWatermark{Position: 11, Identity: 7}
			st.changes = &IndexChanges{Paths: []string{sub}, Watermark: IndexWatermark{Position: 11, Identity: 7}}
			st.scanErr = ErrSourceUnavailable
		}},
		{"rebuild-scan-unavailable", func(st *testVolumeSourceState) {
			st.watermark = IndexWatermark{Position: 1, Identity: 8} // new identity forces full rebuild
			st.scanErr = ErrSourceUnavailable
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &testVolumeSourceState{watermark: IndexWatermark{Position: 10, Identity: 7}, ntfs: true}
			tc.setup(st)
			source.set(root, st)
			got, err := owner.Load(ctx, vol)
			if err != nil {
				t.Fatalf("expected stale fallback, got error: %v", err)
			}
			if !got.Stale {
				t.Fatal("fallback result must have Stale=true")
			}
			if got == cached {
				t.Fatal("stale fallback must return a shallow copy, not the cached pointer")
			}
			if cached.Stale {
				t.Fatal("stale fallback mutated the cached snapshot")
			}
			if got.Tree != cached.Tree {
				t.Fatal("stale fallback should reuse the cached tree")
			}
		})
	}

	// Case 4: Cold owner (disk cache only) + ErrSourceUnavailable -> returns Stale=true copy.
	coldSource := newMultiVolumeTestSource()
	coldSource.set(root, &testVolumeSourceState{currentErr: ErrSourceUnavailable})
	coldOwner := NewDiskIndexWithCache(ctx, cache, coldSource)
	defer func() {
		coldOwner.Close()
		_ = coldOwner.Flush(context.Background())
	}()
	staleDisk, err := coldOwner.Load(ctx, vol)
	if err != nil || !staleDisk.Stale || staleDisk.FileCount != 1 || !staleDisk.Tree.ntfs {
		t.Fatalf("cold disk fallback failed: %+v %v", staleDisk, err)
	}
	if cached := coldOwner.Peek(vol); cached == nil || !cached.Stale {
		t.Fatalf("cached snapshot stored during cold stale fallback must stay stale until refreshed: %+v", cached)
	}

	// Once source becomes available again, Load returns a fresh non-stale snapshot.
	coldSource.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 12, Identity: 7},
		ntfs:      true,
	})
	recovered, err := coldOwner.Load(ctx, vol)
	if err != nil || recovered.Stale {
		t.Fatalf("recovery after unavailable failed: %+v %v", recovered, err)
	}
	if peek := coldOwner.Peek(vol); peek == nil || peek.Stale {
		t.Fatalf("Peek did not clear Stale after recovery: %+v", peek)
	}
	if err := coldOwner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDiskIndexCacheSchemeAWatermarkIdentityNTFSAndCompatibility(t *testing.T) {
	// Part 1: macOS backward compatibility (WatermarkIdentity == 0 && !NTFS).
	t.Run("macos-byte-for-byte-compat", func(t *testing.T) {
		c, v, tree := diskCacheFixture(t)
		blocked := []string{filepath.Join(v.Mount, "project", "node_modules")}
		tree.SetBlockedSubtrees(blocked)
		if _, err := c.Save(v, tree, 42); err != nil {
			t.Fatal(err)
		}
		base, _ := c.Paths(v)
		baseBytes := diskCacheRead(t, base)
		checksum := cacheU64(baseBytes, 72)
		covPath := diskIndexCoveragePath(base, checksum)
		covBytes := diskCacheRead(t, covPath)

		// Sidecar JSON must omit watermark_identity and ntfs completely.
		if bytes.Contains(covBytes, []byte("watermark_identity")) || bytes.Contains(covBytes, []byte("ntfs")) {
			t.Fatalf("legacy macOS sidecar JSON included Scheme A fields: %s", string(covBytes))
		}
		// Header digest at offset 96 must equal the legacy blocked-only checksum.
		blockedJSON, err := json.Marshal(blocked)
		if err != nil {
			t.Fatal(err)
		}
		wantDigest := cacheChecksum(blockedJSON, len(blockedJSON))
		if gotDigest := cacheU64(baseBytes, 96); gotDigest != wantDigest {
			t.Fatalf("legacy header digest changed: got %#x, want %#x", gotDigest, wantDigest)
		}
	})

	// Part 2: NTFS flag and WatermarkIdentity round-trip, monotonicity, and identity change.
	t.Run("identity-monotonicity-and-ntfs-roundtrip", func(t *testing.T) {
		c, v, tree := diskCacheFixture(t)
		tree.ntfs = true
		wm1 := IndexWatermark{Position: 1000, Identity: 0x01DB000012345678}
		if _, err := c.SaveWatermark(v, tree, wm1); err != nil {
			t.Fatal(err)
		}
		loaded, err := c.Load(v)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Watermark() != wm1 || !loaded.Scan.Tree.ntfs {
			t.Fatalf("Scheme A metadata/NTFS lost on base load: %+v ntfs=%v", loaded.DiskIndexMetadata, loaded.Scan.Tree.ntfs)
		}

		// Same Identity with lower Position must be rejected (in-memory & on-disk).
		staleWM := IndexWatermark{Position: 999, Identity: wm1.Identity}
		if _, err := c.SaveWatermark(v, tree, staleWM); !errors.Is(err, ErrDiskIndexStale) {
			t.Fatalf("expected ErrDiskIndexStale for regressed Position with same Identity, got %v", err)
		}
		base, _ := c.Paths(v)
		diskIndexWrites.Lock()
		delete(diskIndexWrites.watermarks, base)
		diskIndexWrites.Unlock()
		if _, err := c.SaveWatermark(v, tree, staleWM); !errors.Is(err, ErrDiskIndexStale) {
			t.Fatalf("expected disk ErrDiskIndexStale for regressed Position with same Identity, got %v", err)
		}

		// Same Identity with higher Position writes an incremental delta preserving Identity & NTFS.
		wm2 := IndexWatermark{Position: 1500, Identity: wm1.Identity}
		next := loaded.Scan.Tree.Clone()
		if !next.UpsertFileWithMtime(filepath.Join(v.Mount, "project", "usn.bin"), 256, 77) {
			t.Fatal("upsert failed")
		}
		r, err := c.PersistIncrementalWatermark(v, next, wm2)
		if err != nil || !r.Delta || r.Watermark() != wm2 {
			t.Fatalf("incremental delta with same Identity failed: %+v %v", r, err)
		}
		loaded, err = c.Load(v)
		if err != nil || !loaded.DeltaApplied || loaded.Watermark() != wm2 || !loaded.Scan.Tree.ntfs {
			t.Fatalf("delta reload lost Identity or NTFS: %+v ntfs=%v err=%v", loaded.DiskIndexMetadata, loaded.Scan.Tree.ntfs, err)
		}

		// New Identity with Position=0 (< prev.Position) MUST succeed on full Save (USN journal recreate).
		wm3 := IndexWatermark{Position: 0, Identity: wm1.Identity + 1}
		if _, err := c.SaveWatermark(v, loaded.Scan.Tree, wm3); err != nil {
			t.Fatalf("full Save with new Identity and reset Position failed: %v", err)
		}
		loaded, err = c.Load(v)
		if err != nil || loaded.Watermark() != wm3 || !loaded.Scan.Tree.ntfs {
			t.Fatalf("reloaded new Identity base mismatch: %+v ntfs=%v err=%v", loaded.DiskIndexMetadata, loaded.Scan.Tree.ntfs, err)
		}

		// Incremental persist with yet another Identity must compact to a new base instead of writing a mismatched delta.
		wm4 := IndexWatermark{Position: 5, Identity: wm3.Identity + 1}
		r, err = c.PersistIncrementalWatermark(v, loaded.Scan.Tree, wm4)
		if err != nil || r.Delta || !r.Compacted || r.Watermark() != wm4 {
			t.Fatalf("incremental persist with new Identity did not compact: %+v %v", r, err)
		}
		loaded, err = c.Load(v)
		if err != nil || loaded.DeltaApplied || loaded.Watermark() != wm4 || !loaded.Scan.Tree.ntfs {
			t.Fatalf("compacted new Identity load mismatch: %+v ntfs=%v err=%v", loaded.DiskIndexMetadata, loaded.Scan.Tree.ntfs, err)
		}
	})

	// Part 3: Tampering with watermark_identity or ntfs in sidecar is rejected.
	t.Run("tampering-rejected", func(t *testing.T) {
		c, v, tree := diskCacheFixture(t)
		tree.ntfs = true
		wm := IndexWatermark{Position: 50, Identity: 999}
		if _, err := c.SaveWatermark(v, tree, wm); err != nil {
			t.Fatal(err)
		}
		base, _ := c.Paths(v)
		baseBytes := diskCacheRead(t, base)
		covPath := diskIndexCoveragePath(base, cacheU64(baseBytes, 72))
		good := diskCacheRead(t, covPath)

		for name, mutate := range map[string]func(*diskIndexCoverage){
			"identity-changed": func(cov *diskIndexCoverage) { cov.WatermarkIdentity++ },
			"identity-zeroed":  func(cov *diskIndexCoverage) { cov.WatermarkIdentity = 0 },
			"ntfs-cleared":     func(cov *diskIndexCoverage) { cov.NTFS = false },
		} {
			t.Run(name, func(t *testing.T) {
				var cov diskIndexCoverage
				if err := json.Unmarshal(good, &cov); err != nil {
					t.Fatal(err)
				}
				mutate(&cov)
				b, err := json.Marshal(cov)
				if err != nil {
					t.Fatal(err)
				}
				diskCacheWrite(t, covPath, b)
				if _, err := c.Load(v); !errors.Is(err, ErrDiskIndexIncomplete) {
					t.Fatalf("tampered coverage (%s) accepted: %v", name, err)
				}
			})
		}
	})
}

func TestDiskIndexPathSetAndCoalesceCaseHandling(t *testing.T) {
	root := diskCacheVolumeDir(t)
	a := filepath.Join(root, "Alpha")
	ab := filepath.Join(root, "Alpha", "Sub")
	ax := filepath.Join(root, "Alpha-Extra")

	if runtime.GOOS == "windows" {
		lowerA := strings.ToLower(a)
		upperAB := strings.ToUpper(ab)
		roots := coalesceDiskIndexRoots([]string{upperAB, ax, lowerA})
		if len(roots) != 2 {
			t.Fatalf("case-insensitive coalesce failed on Windows: %v", roots)
		}
		set := make(diskIndexPathSet)
		set.add(lowerA)
		if !set.contains(upperAB) {
			t.Fatalf("diskIndexPathSet missed case-variant descendant on Windows")
		}
		if set.contains(ax) {
			t.Fatalf("diskIndexPathSet violated component boundary on Windows")
		}
	} else {
		roots := coalesceDiskIndexRoots([]string{ab, ax, a})
		if len(roots) != 2 || !slices.Contains(roots, a) || !slices.Contains(roots, ax) {
			t.Fatalf("coalesce failed: %v", roots)
		}
		set := make(diskIndexPathSet)
		set.add(a)
		if !set.contains(ab) || set.contains(ax) {
			t.Fatalf("diskIndexPathSet mismatch")
		}
	}
}

type scriptedChangesSource struct {
	*multiVolumeTestSource
	mu        sync.Mutex
	calls     int
	sinceSeen []IndexWatermark
	script    func(call int, since IndexWatermark) (*IndexChanges, error)
}

func (s *scriptedChangesSource) Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error) {
	s.mu.Lock()
	call := s.calls
	s.calls++
	s.sinceSeen = append(s.sinceSeen, since)
	fn := s.script
	s.mu.Unlock()
	if fn != nil {
		return fn(call, since)
	}
	return s.multiVolumeTestSource.Changes(ctx, mount, since, cacheDir)
}

func TestDiskIndexInteractiveIncompleteCatchUpAndBackgroundSingleRound(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	vol := VolumeFromMountPoint(root)
	writeTestFile(t, filepath.Join(root, "base.bin"), 100)

	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	baseSrc := newMultiVolumeTestSource()
	baseSrc.set(root, &testVolumeSourceState{watermark: IndexWatermark{Position: 10, Identity: 77}})
	src := &scriptedChangesSource{multiVolumeTestSource: baseSrc}
	owner := NewDiskIndexWithCache(ctx, cache, src)
	defer func() {
		owner.Close()
		_ = owner.Flush(context.Background())
	}()

	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}

	// Prepare 3 incremental batches where rounds 0 and 1 are Incomplete=true.
	r1 := filepath.Join(root, "r1.bin")
	r2 := filepath.Join(root, "r2.bin")
	r3 := filepath.Join(root, "r3.bin")
	writeTestFile(t, r1, 111)
	writeTestFile(t, r2, 222)
	writeTestFile(t, r3, 333)
	baseSrc.set(root, &testVolumeSourceState{watermark: IndexWatermark{Position: 40, Identity: 77}, forbidFull: true})
	src.script = func(call int, since IndexWatermark) (*IndexChanges, error) {
		switch since.Position {
		case 10:
			return &IndexChanges{Paths: []string{r1}, Watermark: IndexWatermark{Position: 20, Identity: 77}, Incomplete: true}, nil
		case 20:
			return &IndexChanges{Paths: []string{r2}, Watermark: IndexWatermark{Position: 30, Identity: 77}, Incomplete: true}, nil
		case 30:
			return &IndexChanges{Paths: []string{r3}, Watermark: IndexWatermark{Position: 40, Identity: 77}, Incomplete: false}, nil
		default:
			return nil, fmt.Errorf("unexpected since %+v", since)
		}
	}

	caughtUp, err := owner.Load(ctx, vol)
	if err != nil {
		t.Fatalf("interactive catch-up Load failed: %v", err)
	}
	if src.calls != 3 {
		t.Fatalf("expected 3 catch-up rounds, got %d (sinceSeen=%+v)", src.calls, src.sinceSeen)
	}
	for _, p := range []string{r1, r2, r3} {
		if _, ok := caughtUp.Tree.FindNodeByPath(p); !ok {
			t.Fatalf("caught-up tree missing %q", p)
		}
	}

	// Background Advance must remain single-round even when Incomplete=true.
	r4 := filepath.Join(root, "r4.bin")
	writeTestFile(t, r4, 444)
	src.mu.Lock()
	src.calls = 0
	src.sinceSeen = nil
	src.script = func(call int, since IndexWatermark) (*IndexChanges, error) {
		return &IndexChanges{
			Paths:      []string{r4},
			Watermark:  IndexWatermark{Position: since.Position + 10, Identity: 77},
			Incomplete: true,
		}, nil
	}
	src.mu.Unlock()
	baseSrc.set(root, &testVolumeSourceState{watermark: IndexWatermark{Position: 999, Identity: 77}, forbidFull: true})

	advanced, err := owner.Advance(ctx)
	if err != nil || !advanced {
		t.Fatalf("background Advance failed: advanced=%v err=%v", advanced, err)
	}
	if src.calls != 1 {
		t.Fatalf("background Advance must run 1 round, got %d", src.calls)
	}

	// Interactive Load must bound catch-up to interactiveReplayMaxRounds (4).
	src.mu.Lock()
	src.calls = 0
	src.sinceSeen = nil
	src.mu.Unlock()
	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatalf("bounded interactive catch-up failed: %v", err)
	}
	if src.calls != interactiveReplayMaxRounds {
		t.Fatalf("expected bounded %d rounds, got %d", interactiveReplayMaxRounds, src.calls)
	}

	// Stalled watermark (no progress) must break after 1 round instead of spinning.
	src.mu.Lock()
	src.calls = 0
	src.script = func(call int, since IndexWatermark) (*IndexChanges, error) {
		return &IndexChanges{Watermark: since, Incomplete: true}, nil
	}
	src.mu.Unlock()
	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatalf("stalled interactive catch-up failed: %v", err)
	}
	if src.calls != 1 {
		t.Fatalf("stalled Incomplete batch should stop after 1 round, got %d", src.calls)
	}

	// ErrSourceUnavailable mid-catch-up falls back to Stale without error.
	src.mu.Lock()
	src.calls = 0
	src.script = func(call int, since IndexWatermark) (*IndexChanges, error) {
		if call == 0 {
			return &IndexChanges{Watermark: IndexWatermark{Position: since.Position + 5, Identity: 77}, Incomplete: true}, nil
		}
		return nil, ErrSourceUnavailable
	}
	src.mu.Unlock()
	stale, err := owner.Load(ctx, vol)
	if err != nil || !stale.Stale {
		t.Fatalf("expected Stale fallback on mid-catch-up ErrSourceUnavailable, got %+v err=%v", stale, err)
	}
}

func TestDiskIndexRefreshSkipsMustRescanCoveredPathsAndParallelLstats(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	vol := VolumeFromMountPoint(root)

	mustDir := filepath.Join(root, "bulk")
	mustSub := filepath.Join(mustDir, "sub")
	otherDir := filepath.Join(root, "other")
	writeTestFile(t, filepath.Join(mustSub, "inside-a.bin"), 100)
	writeTestFile(t, filepath.Join(otherDir, "keep.bin"), 50)

	src := newMultiVolumeTestSource()
	src.set(root, &testVolumeSourceState{watermark: IndexWatermark{Position: 1, Identity: 1}})
	initial, err := src.Scan(ctx, vol, false)
	if err != nil {
		t.Fatal(err)
	}

	// Create many files both inside mustDir and in otherDir.
	var paths []string
	for i := range 32 {
		inPath := filepath.Join(mustSub, fmt.Sprintf("in-%02d.bin", i))
		writeTestFile(t, inPath, 10+i)
		paths = append(paths, inPath)
		outPath := filepath.Join(otherDir, fmt.Sprintf("out-%02d.bin", i))
		writeTestFile(t, outPath, 20+i)
		paths = append(paths, outPath)
	}
	// Add a phantom path under mustDir that does NOT exist on disk; because it
	// is covered by MustRescan, refreshDiskIndex skips Lstat for it and relies
	// solely on the coalesced mustDir subtree scan.
	paths = append(paths, filepath.Join(mustSub, "never-existed.bin"))

	// Also test removing keep.bin in otherDir.
	if err := os.Remove(filepath.Join(otherDir, "keep.bin")); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, filepath.Join(otherDir, "keep.bin"))

	changes := &IndexChanges{
		MustRescan: []string{mustSub, mustDir},
		Paths:      paths,
		Watermark:  IndexWatermark{Position: 2, Identity: 1},
	}
	updated, err := refreshDiskIndex(ctx, initial, changes, src)
	if err != nil {
		t.Fatalf("refreshDiskIndex failed: %v", err)
	}
	st := src.stateFor(root)
	if st.subScans != 1 {
		t.Fatalf("expected MustRescan to coalesce to 1 subtree scan, got %d", st.subScans)
	}
	if _, ok := updated.Tree.FindNodeByPath(filepath.Join(otherDir, "keep.bin")); ok {
		t.Fatal("removed file keep.bin still present")
	}
	for i := range 32 {
		if _, ok := updated.Tree.FindNodeByPath(filepath.Join(mustSub, fmt.Sprintf("in-%02d.bin", i))); !ok {
			t.Fatalf("missing mustDir file in-%02d.bin", i)
		}
		if _, ok := updated.Tree.FindNodeByPath(filepath.Join(otherDir, fmt.Sprintf("out-%02d.bin", i))); !ok {
			t.Fatalf("missing parallel-lstat file out-%02d.bin", i)
		}
	}
}

func TestValidateDiskTreeUnusedTombstoneParentPolicy(t *testing.T) {
	c, v, _ := diskCacheFixture(t)
	tree := NewSizeTree(v, []TreeIndexEntry{
		{Used: true, IsDir: true, Name: "root"},
		{Parent: math.MaxUint32, Used: false, Name: ""}, // unused MFT-style slot
		{Parent: 0, Used: true, Name: "live.bin", Size: 42, Mtime: 9},
	})
	// Full base validation (ordered=false) drops unused slots and must accept them.
	if err := validateDiskTree(tree, false); err != nil {
		t.Fatalf("validateDiskTree(ordered=false) rejected unused tombstone: %v", err)
	}
	// Ordered delta validation (ordered=true) encodes appended tombstones into
	// 30-bit parent fields and must still reject out-of-range tombstone parents.
	if err := validateDiskTree(tree, true); err == nil {
		t.Fatal("validateDiskTree(ordered=true) accepted out-of-range tombstone parent")
	}
	// Saving full base must succeed and omit the unused slot.
	if _, err := c.Save(v, tree, 1); err != nil {
		t.Fatalf("Save with unused tombstone failed: %v", err)
	}
	loaded, err := c.Load(v)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	if loaded.FileCount != 1 || loaded.DirCount != 1 || loaded.TotalSize != 42 {
		t.Fatalf("reloaded stats wrong: %+v", loaded.DiskIndexMetadata)
	}
	// Live nodes with invalid parent MUST still be rejected strictly.
	badLive := NewSizeTree(v, []TreeIndexEntry{
		{Used: true, IsDir: true, Name: "root"},
		{Parent: math.MaxUint32, Used: true, Name: "orphan.bin", Size: 1},
	})
	if err := validateDiskTree(badLive, false); err == nil {
		t.Fatal("validateDiskTree relaxed live-node parent invariant")
	}
}

func shortTestVolume(letter byte) VolumeID {
	if runtime.GOOS == "windows" {
		return VolumeFromDriveLetter(letter)
	}
	return VolumeFromMountPoint("/" + strings.ToLower(string(letter)))
}

func cleanupTestDiskIndex(t *testing.T, idx *DiskIndex) {
	t.Helper()
	t.Cleanup(func() {
		idx.Close()
		_ = idx.Flush(context.Background())
		for _, v := range idx.snapshotVolumeEntries() {
			if v.cached != nil && v.cached.Tree != nil && v.cached.Tree.base != nil {
				v.cached.Tree.base.mapped.close()
			}
		}
	})
}

func TestDiskIndexPrunePathsKeepsReplay(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	keepPath := filepath.Join(root, "keep.bin")
	gonePath := filepath.Join(root, "gone.bin")
	newPath := filepath.Join(root, "new-bg.bin")
	if err := os.WriteFile(keepPath, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gonePath, make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{watermark: IndexWatermark{Identity: 1, Position: 10}}
	src.set(root, st)

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)
	initial, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if initial.FileCount != 2 {
		t.Fatalf("initial FileCount = %d, want 2", initial.FileCount)
	}

	// Background Advance adds new-bg.bin and advances watermark to 20.
	if err := os.WriteFile(newPath, make([]byte, 300), 0o644); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	st.watermark = IndexWatermark{Identity: 1, Position: 20}
	st.changes = &IndexChanges{
		Paths:     []string{newPath},
		Watermark: st.watermark,
	}
	src.mu.Unlock()
	advanced, err := idx.Advance(ctx)
	if err != nil || !advanced {
		t.Fatalf("Advance = (%v, %v), want (true, nil)", advanced, err)
	}

	// User deletes gone.bin while UI still held the pre-Advance snapshot.
	if err := os.Remove(gonePath); err != nil {
		t.Fatal(err)
	}
	pruned, changed, err := idx.PrunePaths(ctx, vol, []string{gonePath}, PruneProofUnknown)
	if err != nil || !changed || pruned == nil {
		t.Fatalf("PrunePaths = (%v, %v, %v), want changed non-nil", pruned, changed, err)
	}
	if _, ok := pruned.Tree.FindNodeByPath(gonePath); ok {
		t.Fatal("pruned tree still contains gone.bin")
	}
	if _, ok := pruned.Tree.FindNodeByPath(newPath); !ok {
		t.Fatal("PrunePaths lost background-replayed new-bg.bin")
	}
	if peek := idx.Peek(vol); peek != pruned {
		t.Fatal("DiskIndex.Peek did not expose pruned latest snapshot")
	}
	if v := idx.lookupVolumeEntry(vol); v == nil || v.watermark.Position != 20 {
		t.Fatalf("watermark drifted: %+v", v)
	}
}

func TestDiskIndexNoJournalFullScan(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	if err := os.WriteFile(filepath.Join(root, "a.bin"), make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{currentErr: ErrJournalUnavailable}
	src.set(root, st)

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)

	res1, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatalf("Load with inactive journal failed: %v", err)
	}
	if res1.Stale || res1.Incomplete || res1.FileCount != 1 {
		t.Fatalf("unexpected scan result: %+v", res1)
	}
	if err := idx.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Load(vol); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inactive-journal scan must not persist replayable cache, got err=%v", err)
	}

	// Second Load must perform another full scan rather than trusting an
	// unwatermarked snapshot as caught up.
	res2, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatalf("second Load failed: %v", err)
	}
	if res2.Stale || st.fullScans != 2 {
		t.Fatalf("expected 2 full scans without journal, got fullScans=%d stale=%v", st.fullScans, res2.Stale)
	}
}

func TestDiskIndexIncompleteReplay(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	f1 := filepath.Join(root, "one.bin")
	if err := os.WriteFile(f1, make([]byte, 50), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{watermark: IndexWatermark{Identity: 9, Position: 100}}
	src.set(root, st)

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)
	if _, err := idx.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}

	// Force the partial replay's background persist to compact and rebind so
	// we verify compaction rebind preserves Incomplete on Peek.
	if err := idx.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if base, _ := cache.Paths(vol); base != "" {
		if peek := idx.Peek(vol); peek != nil && peek.Tree != nil && peek.Tree.base != nil {
			oldMapped := peek.Tree.base.mapped
			t.Cleanup(oldMapped.close)
		}
		// Rename (not close) keeps any active read-only mapping valid while
		// forcing the next incremental persist to publish a fresh compacted base.
		if err := os.Rename(base, base+".moved"); err != nil {
			t.Fatal(err)
		}
	}

	// Source reports Incomplete without advancing past 150 (e.g. cap/EOF hit).
	src.mu.Lock()
	st.watermark = IndexWatermark{Identity: 9, Position: 500}
	st.changes = &IndexChanges{
		Watermark:  IndexWatermark{Identity: 9, Position: 150},
		Incomplete: true,
	}
	src.mu.Unlock()

	partial, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if !partial.Incomplete || partial.Stale {
		t.Fatalf("expected Incomplete=true Stale=false, got %+v", partial)
	}
	// Waiting for background compaction/rebind must preserve Incomplete on Peek.
	if err := idx.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if peek := idx.Peek(vol); peek == nil || !peek.Incomplete {
		t.Fatalf("Flush/rebind cleared Incomplete on Peek: %+v", peek)
	}

	// Even if a source omits Incomplete=true while stalled behind current (500),
	// refresh must still mark Incomplete=true so callers do not trust it as fresh.
	src.mu.Lock()
	st.changes = &IndexChanges{
		Watermark:  IndexWatermark{Identity: 9, Position: 150},
		Incomplete: false,
	}
	src.mu.Unlock()
	stalled, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if !stalled.Incomplete || stalled.Stale {
		t.Fatalf("stalled replay behind current must stay Incomplete=true, got %+v", stalled)
	}

	// Once replay finishes without Incomplete, the flag clears.
	src.mu.Lock()
	st.changes = &IndexChanges{
		Watermark:  IndexWatermark{Identity: 9, Position: 500},
		Incomplete: false,
	}
	src.mu.Unlock()

	caughtUp, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if caughtUp.Incomplete || caughtUp.Stale {
		t.Fatalf("expected caught-up result, got %+v", caughtUp)
	}
}

func TestDiskIndexSecurityChangedRescansBlockedSubtreeOnly(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	blockedDir := filepath.Join(root, "locked")
	otherDir := filepath.Join(root, "open")
	if err := os.MkdirAll(blockedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(blockedDir, "revealed.bin")
	if err := os.WriteFile(secret, make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := SizeTreeFromSnapshot(vol, []TreeSnapshotEntry{
		{Path: root, IsDir: true},
		{Path: blockedDir, IsDir: true},
		{Path: otherDir, IsDir: true},
	})
	tree.SetBlockedSubtrees([]string{blockedDir})
	orig := ScanResult{Volume: vol, Tree: tree}

	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{}
	src.set(root, st)

	// Unblocked SecurityChanged must NOT trigger any subtree rescan.
	noRescan, err := refreshDiskIndex(ctx, orig, &IndexChanges{SecurityChanged: []string{otherDir}}, src)
	if err != nil {
		t.Fatal(err)
	}
	if st.subScans != 0 || len(noRescan.Tree.BlockedSubtrees()) != 1 {
		t.Fatalf("unblocked security change rescanned=%d blocked=%v", st.subScans, noRescan.Tree.BlockedSubtrees())
	}

	// SecurityChanged on the blocked dir itself rescans it and clears coverage gap.
	healed, err := refreshDiskIndex(ctx, orig, &IndexChanges{SecurityChanged: []string{blockedDir}}, src)
	if err != nil {
		t.Fatal(err)
	}
	if st.subScans != 1 || len(healed.Tree.BlockedSubtrees()) != 0 {
		t.Fatalf("blocked security change did not heal gap: subScans=%d blocked=%v", st.subScans, healed.Tree.BlockedSubtrees())
	}
	if _, ok := healed.Tree.FindNodeByPath(secret); !ok {
		t.Fatal("rescanned blocked subtree missing revealed.bin")
	}
}

func TestDiskIndexHardLinkRebuild(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	if err := os.WriteFile(filepath.Join(root, "f.bin"), make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{watermark: IndexWatermark{Identity: 3, Position: 10}}
	src.set(root, st)

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)
	if _, err := idx.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	st.watermark = IndexWatermark{Identity: 3, Position: 20}
	st.changes = &IndexChanges{Watermark: st.watermark, HardLinkChanged: true}
	src.mu.Unlock()

	if _, err := idx.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}
	if st.fullScans != 2 {
		t.Fatalf("HardLinkChanged did not trigger rebuild: fullScans=%d", st.fullScans)
	}
}

func TestDiskIndexPrunePathsKeepsStale(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	keepPath := filepath.Join(root, "keep.bin")
	gonePath := filepath.Join(root, "gone.bin")
	if err := os.WriteFile(keepPath, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gonePath, make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	st := &testVolumeSourceState{watermark: IndexWatermark{Identity: 4, Position: 10}}
	src.set(root, st)

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)
	if _, err := idx.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}
	if err := idx.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate permission failure on subsequent refresh -> cached snapshot becomes Stale.
	src.mu.Lock()
	st.currentErr = ErrSourceUnavailable
	src.mu.Unlock()

	staleRes, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if !staleRes.Stale {
		t.Fatalf("expected Stale=true after ErrSourceUnavailable, got %+v", staleRes)
	}
	if peek := idx.Peek(vol); peek == nil || !peek.Stale {
		t.Fatalf("Peek did not retain Stale=true: %+v", peek)
	}

	// PrunePaths must preserve Stale=true until a real refresh succeeds.
	if err := os.Remove(gonePath); err != nil {
		t.Fatal(err)
	}
	pruned, changed, err := idx.PrunePaths(ctx, vol, []string{gonePath}, PruneProofUnknown)
	if err != nil || !changed || pruned == nil {
		t.Fatalf("PrunePaths = (%v, %v, %v)", pruned, changed, err)
	}
	if !pruned.Stale {
		t.Fatalf("PrunePaths cleared Stale flag: %+v", pruned)
	}
	if peek := idx.Peek(vol); peek == nil || !peek.Stale {
		t.Fatalf("Peek lost Stale after PrunePaths: %+v", peek)
	}

	// Once privileges/source return, Load clears Stale.
	src.mu.Lock()
	st.currentErr = nil
	st.watermark = IndexWatermark{Identity: 4, Position: 20}
	st.changes = &IndexChanges{Watermark: st.watermark}
	src.mu.Unlock()
	fresh, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Stale {
		t.Fatalf("successful refresh did not clear Stale: %+v", fresh)
	}
}

func TestDiskIndexAutoRebindHook(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	if err := os.WriteFile(filepath.Join(root, "a.bin"), make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newMultiVolumeTestSource()
	src.set(root, &testVolumeSourceState{watermark: IndexWatermark{Identity: 5, Position: 10}})

	idx := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, idx)

	reboundCh := make(chan struct{ oldT, newT *SizeTree }, 1)
	idx.SetRebindHook(func(v VolumeID, oldTree, newTree *SizeTree) {
		if v.Mount == vol.Mount {
			reboundCh <- struct{ oldT, newT *SizeTree }{oldTree, newTree}
		}
	})

	initial, err := idx.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Tree.IsMapped() {
		t.Fatal("expected initial full scan to return heap tree")
	}

	// Without calling Load/Advance/Flush, background persist should auto-adopt
	// the rebound mapped tree and fire the hook so UI drops the heap tree.
	select {
	case ev := <-reboundCh:
		if ev.oldT != initial.Tree {
			t.Fatalf("hook oldTree mismatch: got %p, want %p", ev.oldT, initial.Tree)
		}
		if !ev.newT.IsMapped() {
			t.Fatal("hook newTree is not mapped")
		}
		if !ev.newT.IsMappedReplacementOf(ev.oldT) {
			t.Fatal("rebound mapped tree did not identify its predecessor heap tree")
		}
		if ev.newT.Clone().IsMappedReplacementOf(ev.oldT) {
			t.Fatal("cloned mapped tree must not inherit predecessor identity")
		}
		if peek := idx.Peek(vol); peek == nil || peek.Tree != ev.newT {
			t.Fatalf("DiskIndex.Peek did not auto-adopt mapped tree: %+v", peek)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for automatic background rebind hook")
	}
}

func TestDiskIndexBackgroundFailureMarksSnapshotStale(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	vol := VolumeFromMountPoint(root)
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := newMultiVolumeTestSource()
	wm := IndexWatermark{Position: 10, Identity: 1}
	source.set(root, &testVolumeSourceState{watermark: wm})
	owner := NewDiskIndexWithCache(ctx, cache, source)
	cleanupTestDiskIndex(t, owner)
	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	cold := NewDiskIndexWithCache(ctx, cache, source)
	cleanupTestDiskIndex(t, cold)
	unverified, err := cold.Cached(ctx, vol)
	if err != nil || !unverified.Stale {
		t.Fatalf("cold cache was exposed as verified: %+v, %v", unverified, err)
	}
	if advanced, err := cold.Advance(ctx); advanced || err != nil || cold.Peek(vol).Stale {
		t.Fatalf("background did not verify a current cold cache: %v, %v", advanced, err)
	}
	for _, test := range []struct {
		name  string
		state *testVolumeSourceState
		want  error
	}{
		{"access lost", &testVolumeSourceState{currentErr: ErrSourceUnavailable}, ErrSourceUnavailable},
		{"journal reset", &testVolumeSourceState{watermark: IndexWatermark{Position: 1, Identity: 2}}, ErrDiskIndexRebuildNeeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := owner.Peek(vol)
			source.set(root, test.state)
			if advanced, err := owner.Advance(ctx); advanced || !errors.Is(err, test.want) {
				t.Fatalf("Advance = %v, %v, want false, %v", advanced, err, test.want)
			}
			stale := owner.Peek(vol)
			if stale == nil || !stale.Stale || stale.Tree != original.Tree || original.Stale {
				t.Fatalf("failed Advance did not publish a stale copy: before=%v after=%v", original.Stale, stale)
			}
			source.set(root, &testVolumeSourceState{watermark: wm})
			if _, err := owner.Advance(ctx); err != nil {
				t.Fatal(err)
			}
			if got := owner.Peek(vol); got == nil || got.Stale {
				t.Fatalf("successful refresh did not clear Stale: %+v", got)
			}
		})
	}
}

func TestDiskIndexCacheRecoversRetiredBaseAndPreservesOnPrune(t *testing.T) {
	c, _ := diskPruneCache(t)
	v := shortTestVolume('R')
	tree := SizeTreeFromSnapshot(v, []TreeSnapshotEntry{
		{Path: v.Mount, IsDir: true},
		{Path: filepath.Join(v.Mount, "alpha.bin"), Size: 512},
	})
	if _, err := c.Save(v, tree, 77); err != nil {
		t.Fatal(err)
	}
	base, _ := c.Paths(v)
	retired := base + ".retired-0123456789abcdef"
	if err := os.Rename(base, retired); err != nil {
		t.Fatal(err)
	}

	// PruneOrphans must NOT delete the retired backup or its coverage when
	// the formal base file is missing (simulated Windows mid-replace crash).
	if _, err := c.PruneOrphans(v); err != nil {
		t.Fatalf("PruneOrphans failed: %v", err)
	}
	if _, err := os.Lstat(retired); err != nil {
		t.Fatalf("PruneOrphans deleted the only retired backup: %v", err)
	}

	// A reader may overlap an external writer's replacement. It can read
	// the backup but must never promote it into that writer's destination.
	held, ok, err := platform.AcquireFileLock(base + ".lock")
	if err != nil || !ok {
		t.Fatalf("hold writer lock: %v", err)
	}
	defer held.Close()
	loaded, err := c.Load(v)
	if err != nil {
		t.Fatalf("Load failed to recover retired base: %v", err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	if loaded.LastEventID != 77 || loaded.TotalSize != 512 {
		t.Fatalf("recovered index mismatch: %+v", loaded.DiskIndexMetadata)
	}
	diskPruneAssert(t, []string{base}, false)
	diskPruneAssert(t, []string{retired}, true)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PersistIncremental(v, loaded.Scan.Tree, 78); err != nil {
		t.Fatalf("republish retired base under writer lock: %v", err)
	}
	diskPruneAssert(t, []string{base}, true)
}

func TestDiskIndexCachePruneOrphansKeepingRespectsDeltaMtimeAndActiveVolumes(t *testing.T) {
	cache, _ := diskPruneCache(t)
	// Use short synthetic mounts so hex-encoded cache+coverage filenames never
	// hit the 255-char NTFS component limit on long TEMP paths.
	volA := shortTestVolume('U')
	volB := shortTestVolume('V')
	volC := shortTestVolume('W')
	volD := shortTestVolume('X')

	makeTree := func(v VolumeID, name string, size uint64) *SizeTree {
		return SizeTreeFromSnapshot(v, []TreeSnapshotEntry{
			{Path: v.Mount, IsDir: true},
			{Path: filepath.Join(v.Mount, name), Size: size},
		})
	}
	for _, item := range []struct {
		v VolumeID
		n string
	}{
		{volA, "a.bin"},
		{volB, "b.bin"},
		{volC, "c.bin"},
		{volD, "d.bin"},
	} {
		if _, err := cache.Save(item.v, makeTree(item.v, item.n, 100), 1); err != nil {
			t.Fatal(err)
		}
	}
	// volB gets a fresh delta, then its base is aged >30d: delta keeps volB fresh.
	treeB2 := makeTree(volB, "b.bin", 200)
	if _, err := cache.PersistIncremental(volB, treeB2, 2); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-40 * 24 * time.Hour)
	ageGroup := func(v VolumeID, includeDelta bool) {
		base, delta := cache.Paths(v)
		_ = os.Chtimes(base, oldTime, oldTime)
		entries, _ := os.ReadDir(cache.Root())
		for _, e := range entries {
			n := e.Name()
			if diskIndexCoverageNameFor(n, filepath.Base(base)) || (includeDelta && (n == filepath.Base(delta) || diskIndexCoverageNameFor(n, filepath.Base(delta)))) {
				_ = os.Chtimes(filepath.Join(cache.Root(), n), oldTime, oldTime)
			}
		}
	}
	ageGroup(volB, false) // base aged, delta stays fresh
	ageGroup(volC, true)  // old, but protected in keep list
	ageGroup(volD, true)  // old orphan, should be removed

	removed, err := cache.PruneOrphansKeeping(volA, volC)
	if err != nil {
		t.Fatalf("PruneOrphansKeeping failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1 (only volD)", removed)
	}
	for _, kept := range []VolumeID{volA, volB, volC} {
		base, _ := cache.Paths(kept)
		if _, err := os.Lstat(base); err != nil {
			t.Fatalf("expected volume %s to be preserved: %v", kept.Mount, err)
		}
	}
	baseD, _ := cache.Paths(volD)
	if _, err := os.Lstat(baseD); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected orphan volD to be removed, err=%v", err)
	}
}

func TestRefreshDiskIndexNTFSHardLinkModes(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vol := VolumeFromMountPoint(root)
	sameSizePath := filepath.Join(root, "same.bin")
	lockedPath := filepath.Join(root, "locked.bin")
	crossPath := filepath.Join(root, "cross.bin")
	if err := os.WriteFile(sameSizePath, make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockedPath, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(crossPath, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	infoSame, err := os.Lstat(sameSizePath)
	if err != nil {
		t.Fatal(err)
	}
	infoLocked, err := os.Lstat(lockedPath)
	if err != nil {
		t.Fatal(err)
	}
	sameAlloc := platform.AllocatedFileSize(infoSame)
	lockedAlloc := platform.AllocatedFileSize(infoLocked)

	makeOriginal := func() ScanResult {
		tree := NewSizeTree(vol, []TreeIndexEntry{
			{Name: root, Used: true, IsDir: true},
			{Parent: 0, Name: "same.bin", Used: true, Size: sameAlloc, Mtime: 1},
			{Parent: 0, Name: "locked.bin", Used: true, Size: lockedAlloc, Mtime: 1},
		})
		tree.ntfs = true
		scan := ScanResult{Volume: vol, Tree: tree}
		refreshDiskScanTotals(&scan)
		return scan
	}

	origCheck := diskIndexHardLinkCheck
	t.Cleanup(func() { diskIndexHardLinkCheck = origCheck })

	// 1. Unchanged allocated size skips hard-link check completely.
	t.Run("same size skips hardlink check", func(t *testing.T) {
		var calls int
		diskIndexHardLinkCheck = func(string) (bool, bool, bool, error) {
			calls++
			return false, false, false, errors.New("should not be called")
		}
		orig := makeOriginal()
		updated, err := refreshDiskIndex(ctx, orig, &IndexChanges{Paths: []string{sameSizePath}}, nil)
		if err != nil {
			t.Fatalf("refreshDiskIndex failed: %v", err)
		}
		if calls != 0 {
			t.Fatalf("expected 0 hardlink checks for unchanged size, got %d", calls)
		}
		if len(updated.Tree.BlockedSubtrees()) != 0 {
			t.Fatalf("unexpected blocked subtrees: %v", updated.Tree.BlockedSubtrees())
		}
	})

	// 2. Access/sharing denied on a changed file retains previous node and marks
	// unknown coverage instead of forcing a full MFT rebuild.
	t.Run("inaccessible file marks uncertain without rebuild", func(t *testing.T) {
		if err := os.WriteFile(lockedPath, make([]byte, 16384), 0o644); err != nil {
			t.Fatal(err)
		}
		diskIndexHardLinkCheck = func(string) (bool, bool, bool, error) {
			return false, false, true, os.ErrPermission
		}
		orig := makeOriginal()
		updated, err := refreshDiskIndex(ctx, orig, &IndexChanges{Paths: []string{lockedPath}}, nil)
		if err != nil {
			t.Fatalf("inaccessible file triggered rebuild: %v", err)
		}
		idx, ok := updated.Tree.FindNodeByPath(lockedPath)
		if !ok || updated.Tree.SizeOf(idx) != lockedAlloc {
			t.Fatalf("expected previous node size %d to be retained, ok=%v size=%d", lockedAlloc, ok, updated.Tree.SizeOf(idx))
		}
		blocked := updated.Tree.BlockedSubtrees()
		if len(blocked) != 1 || diskIndexPathKey(blocked[0]) != diskIndexPathKey(lockedPath) {
			t.Fatalf("blocked = %v, want [%s]", blocked, lockedPath)
		}
	})

	// 3. Confirmed cross-directory hard link still forces a full rebuild.
	t.Run("confirmed cross-dir hardlink still rebuilds", func(t *testing.T) {
		diskIndexHardLinkCheck = func(string) (bool, bool, bool, error) {
			return true, true, false, nil
		}
		orig := makeOriginal()
		if _, err := refreshDiskIndex(ctx, orig, &IndexChanges{Paths: []string{crossPath}}, nil); !errors.Is(err, ErrDiskIndexRebuildNeeded) {
			t.Fatalf("expected ErrDiskIndexRebuildNeeded, got %v", err)
		}
	})
}

func TestDiskIndexDiscardsSupersededRebind(t *testing.T) {
	owner := &DiskIndex{}
	current := &ScanResult{Stale: true}
	v := &volumeIndex{cached: current}
	v.persist.original = &ScanResult{}
	v.persist.rebound = &ScanResult{}
	owner.adoptPersisted(v)
	if v.cached != current || v.persist.original != nil || v.persist.rebound != nil {
		t.Fatal("superseded save retained obsolete snapshots or replaced newer data")
	}
}

func TestDiskIndexRefreshNoEffectiveChangesSkipsCloneAndPersist(t *testing.T) {
	ctx := context.Background()
	root, err := os.MkdirTemp("", "qcn-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.WriteFile(filepath.Join(root, "a.bin"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vol := VolumeFromMountPoint(root)
	wm := IndexWatermark{Position: 42}
	source := newMultiVolumeTestSource()
	source.set(root, &testVolumeSourceState{watermark: wm})
	owner := NewDiskIndexWithCache(ctx, cache, source)
	cleanupTestDiskIndex(t, owner)

	initial, err := owner.Load(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_, deltaPath := cache.Paths(vol)
	if _, err := os.Lstat(deltaPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no delta after initial save, got err=%v", err)
	}
	// Deliver only the mount root path with unchanged watermark (filtered out to
	// zero effective changes). Must not clone the tree or write an empty delta.
	source.set(root, &testVolumeSourceState{
		watermark: wm,
		changes:   &IndexChanges{Paths: []string{root}, Watermark: wm},
	})
	beforeTree := owner.Peek(vol).Tree
	if advanced, err := owner.Advance(ctx); err != nil || advanced {
		t.Fatalf("Advance = (%v, %v), want (false, nil)", advanced, err)
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if afterTree := owner.Peek(vol).Tree; afterTree != beforeTree {
		t.Fatalf("no-op refresh cloned SizeTree unnecessarily (initial=%p before=%p after=%p)", initial.Tree, beforeTree, afterTree)
	}
	if _, err := os.Lstat(deltaPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no-op refresh with unchanged watermark wrote delta: err=%v", err)
	}

	// Advancing watermark with zero tree changes must still persist metadata-only delta without cloning.
	nextWM := IndexWatermark{Position: 100}
	source.set(root, &testVolumeSourceState{
		watermark: nextWM,
		changes:   &IndexChanges{Paths: []string{root}, Watermark: nextWM},
	})
	if advanced, err := owner.Advance(ctx); err != nil || !advanced {
		t.Fatalf("Advance with watermark progress = (%v, %v), want (true, nil)", advanced, err)
	}
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if afterTree := owner.Peek(vol).Tree; afterTree != beforeTree {
		t.Fatal("watermark-only refresh cloned SizeTree unnecessarily")
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	if !loaded.DeltaApplied || loaded.Watermark() != nextWM {
		t.Fatalf("expected persisted metadata-only delta at %+v, got delta=%v wm=%+v", nextWM, loaded.DeltaApplied, loaded.Watermark())
	}
}

type barrierDiskIndexSource struct {
	*multiVolumeTestSource
	entered chan struct{}
	release chan struct{}
}

func (s *barrierDiskIndexSource) Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error) {
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.multiVolumeTestSource.Changes(ctx, mount, since, cacheDir)
}

func TestDiskIndexAdvanceRunsVolumesConcurrently(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rootA, err := os.MkdirTemp("", "qca-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootA) })
	rootB, err := os.MkdirTemp("", "qcb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootB) })
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := newMultiVolumeTestSource()
	base.set(rootA, &testVolumeSourceState{watermark: IndexWatermark{Position: 1}})
	base.set(rootB, &testVolumeSourceState{watermark: IndexWatermark{Position: 1}})
	source := &barrierDiskIndexSource{
		multiVolumeTestSource: base,
		entered:               make(chan struct{}, 2),
		release:               make(chan struct{}),
	}
	owner := NewDiskIndexWithCache(ctx, cache, source)
	cleanupTestDiskIndex(t, owner)

	if _, err := owner.Load(ctx, VolumeFromMountPoint(rootA)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Load(ctx, VolumeFromMountPoint(rootB)); err != nil {
		t.Fatal(err)
	}

	base.set(rootA, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 2},
		changes:   &IndexChanges{Watermark: IndexWatermark{Position: 2}},
	})
	base.set(rootB, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 2},
		changes:   &IndexChanges{Watermark: IndexWatermark{Position: 2}},
	})

	done := make(chan error, 1)
	go func() {
		_, err := owner.Advance(ctx)
		done <- err
	}()
	for range 2 {
		select {
		case <-source.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("Advance did not enter both volumes concurrently")
		}
	}
	close(source.release)
	if err := <-done; err != nil {
		t.Fatalf("Advance failed: %v", err)
	}
}

func TestDiskIndexCompactThresholdScalesWithLargeBase(t *testing.T) {
	if got := diskIndexCompactThreshold(0); got != DiskIndexDeltaCompactThreshold {
		t.Fatalf("threshold(0) = %d, want %d", got, DiskIndexDeltaCompactThreshold)
	}
	if got := diskIndexCompactThreshold(500_000); got != DiskIndexDeltaCompactThreshold {
		t.Fatalf("threshold(500k) = %d, want %d", got, DiskIndexDeltaCompactThreshold)
	}
	if got := diskIndexCompactThreshold(8_000_000); got != 800_000 {
		t.Fatalf("threshold(8M) = %d, want 800000", got)
	}
	if got := diskIndexCompactThreshold(20_000_000); got != diskIndexDeltaCompactMaxThreshold {
		t.Fatalf("threshold(20M) = %d, want %d", got, diskIndexDeltaCompactMaxThreshold)
	}
}

type recordingSizedSubtreeSource struct {
	*multiVolumeTestSource
	mu    sync.Mutex
	calls []struct {
		mount      string
		estimated  uint64
		totalRoots int
	}
}

func (s *recordingSizedSubtreeSource) ScanSubtree(ctx context.Context, volume VolumeID, estimated uint64, totalRoots int) (ScanResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, struct {
		mount      string
		estimated  uint64
		totalRoots int
	}{volume.Mount, estimated, totalRoots})
	s.mu.Unlock()
	return s.multiVolumeTestSource.Scan(ctx, volume, true)
}

func TestDiskIndexSubtreeScanPassesEstimatedSizeToSizedScanner(t *testing.T) {
	root, err := os.MkdirTemp("", "qclpt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	smallDir := filepath.Join(root, "a_small")
	bigDir := filepath.Join(root, "z_big")
	for _, d := range []string{smallDir, bigDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	vol := VolumeFromMountPoint(root)
	snap := []TreeSnapshotEntry{
		{Path: root, IsDir: true},
		{Path: smallDir, IsDir: true},
		{Path: filepath.Join(smallDir, "f0"), Size: 1},
		{Path: bigDir, IsDir: true},
	}
	for i := range 20 {
		snap = append(snap, TreeSnapshotEntry{Path: filepath.Join(bigDir, fmt.Sprintf("f%d", i)), Size: 1})
	}
	orig := ScanResult{Volume: vol, Tree: SizeTreeFromSnapshot(vol, snap)}
	src := &recordingSizedSubtreeSource{multiVolumeTestSource: newMultiVolumeTestSource()}
	if _, err := refreshDiskIndex(context.Background(), orig, &IndexChanges{
		Paths:     []string{smallDir, bigDir},
		Watermark: IndexWatermark{Position: 2},
	}, src); err != nil {
		t.Fatalf("refreshDiskIndex failed: %v", err)
	}
	if len(src.calls) != 2 {
		t.Fatalf("expected 2 ScanSubtree calls, got %+v", src.calls)
	}
	byMount := map[string]uint64{}
	for _, c := range src.calls {
		if c.totalRoots != 2 {
			t.Fatalf("totalRoots = %d, want 2", c.totalRoots)
		}
		byMount[diskIndexPathKey(c.mount)] = c.estimated
	}
	if byMount[diskIndexPathKey(smallDir)] != 1 || byMount[diskIndexPathKey(bigDir)] != 20 {
		t.Fatalf("unexpected estimated counts: %+v", byMount)
	}
}

type countingChangesSource struct {
	*multiVolumeTestSource
	changeCalls atomic.Int32
}

func (s *countingChangesSource) Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error) {
	s.changeCalls.Add(1)
	return s.multiVolumeTestSource.Changes(ctx, mount, since, cacheDir)
}

func TestDiskIndexScheduledAdvanceSkipsVolumeNeedingRebuildUntilLoad(t *testing.T) {
	ctx := context.Background()
	root, err := os.MkdirTemp("", "qcrb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.WriteFile(filepath.Join(root, "a.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vol := VolumeFromMountPoint(root)
	base := newMultiVolumeTestSource()
	base.set(root, &testVolumeSourceState{watermark: IndexWatermark{Position: 10, Identity: 1}})
	src := &countingChangesSource{multiVolumeTestSource: base}
	owner := NewDiskIndexWithCache(ctx, cache, src)
	cleanupTestDiskIndex(t, owner)

	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatal(err)
	}
	// Simulate hard-link change requiring rebuild.
	base.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 20, Identity: 1},
		changes:   &IndexChanges{Watermark: IndexWatermark{Position: 20, Identity: 1}, HardLinkChanged: true},
	})
	if _, err := owner.advanceScheduled(ctx); !errors.Is(err, ErrDiskIndexRebuildNeeded) {
		t.Fatalf("first scheduled advance = %v, want ErrDiskIndexRebuildNeeded", err)
	}
	if calls := src.changeCalls.Load(); calls != 1 {
		t.Fatalf("changeCalls after first scheduled advance = %d, want 1", calls)
	}
	if peek := owner.Peek(vol); peek == nil || !peek.Stale {
		t.Fatalf("expected stale snapshot after rebuild-needed failure, got %+v", peek)
	}
	// Subsequent scheduled ticks must skip the volume without re-reading USN/FSEvents.
	if adv, err := owner.advanceScheduled(ctx); adv || err != nil {
		t.Fatalf("second scheduled advance = (%v, %v), want (false, nil)", adv, err)
	}
	if calls := src.changeCalls.Load(); calls != 1 {
		t.Fatalf("scheduled advance re-read changes for rebuild-needed volume: calls=%d", calls)
	}
	// Interactive Load rebuilds the volume and re-enables scheduled ticks.
	base.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 20, Identity: 1},
		changes:   &IndexChanges{Watermark: IndexWatermark{Position: 20, Identity: 1}, HardLinkChanged: true},
	})
	if _, err := owner.Load(ctx, vol); err != nil {
		t.Fatalf("interactive Load rebuild failed: %v", err)
	}
	callsAfterLoad := src.changeCalls.Load()
	base.set(root, &testVolumeSourceState{
		watermark: IndexWatermark{Position: 30, Identity: 1},
		changes:   &IndexChanges{Watermark: IndexWatermark{Position: 30, Identity: 1}},
	})
	if adv, err := owner.advanceScheduled(ctx); !adv || err != nil {
		t.Fatalf("scheduled advance after rebuild = (%v, %v), want (true, nil)", adv, err)
	}
	if src.changeCalls.Load() != callsAfterLoad+1 {
		t.Fatalf("scheduled advance did not resume after interactive rebuild")
	}
}
