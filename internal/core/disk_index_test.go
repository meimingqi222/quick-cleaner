package core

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
	if cached := coldOwner.Peek(vol); cached == nil || cached.Stale {
		t.Fatalf("cached snapshot stored during cold stale fallback must stay non-stale: %+v", cached)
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
