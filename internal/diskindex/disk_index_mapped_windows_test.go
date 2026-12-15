//go:build windows

package diskindex

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func TestWindowsMappedLiveReplacementAndRetiredPrune(t *testing.T) {
	cacheDir := t.TempDir()
	volDir := diskCacheVolumeDir(t)
	vol := VolumeFromMountPointWithLabel(volDir, "WinVol")
	cache, err := NewDiskIndexCache(cacheDir)
	if err != nil {
		t.Fatal(err)
	}

	oldTree := NewSizeTree(vol, []TreeIndexEntry{
		{Used: true, IsDir: true, Name: "WinVol"},
		{Parent: 0, Used: true, IsDir: true, Name: "docs"},
		{Parent: 1, Used: true, Name: "old.bin", Size: 1111, Mtime: 10},
		{Parent: 1, Used: true, Name: "keep.bin", Size: 2222, Mtime: 11},
	})
	oldTree.ntfs = true
	wm1 := IndexWatermark{Position: 100, Identity: 0xAA55}
	if _, err := cache.SaveWatermark(vol, oldTree, wm1); err != nil {
		t.Fatalf("save v1: %v", err)
	}

	oldLoaded, err := cache.Load(vol)
	if err != nil {
		t.Fatalf("load v1: %v", err)
	}
	if oldLoaded.Scan.Tree.base == nil {
		t.Fatal("v1 was not mapped on Windows")
	}
	defer oldLoaded.Scan.Tree.base.mapped.close()

	// Probe raw os.Rename directly on a mapped base (on Windows versions where
	// MoveFileExW rejects overwriting a mapped target, replaceDiskIndexFile
	// falls back to move-aside-and-rename).
	basePath, _ := cache.Paths(vol)
	probeTmp := filepath.Join(cacheDir, ".probe-rename.tmp")
	diskCacheWrite(t, probeTmp, []byte("probe"))
	probeErr := os.Rename(probeTmp, basePath)
	if probeErr == nil {
		// Restore v1 before running SaveWatermark if raw rename succeeded.
		t.Fatalf("unexpected: raw os.Rename overwrote actively mapped file without error")
	}
	_ = os.Remove(probeTmp)
	t.Logf("raw os.Rename on mapped base failed as expected: %v", probeErr)

	// Publish a brand-new base while oldLoaded holds an active MapViewOfFile view.
	newTree := NewSizeTree(vol, []TreeIndexEntry{
		{Used: true, IsDir: true, Name: "WinVol"},
		{Parent: 0, Used: true, IsDir: true, Name: "docs"},
		{Parent: 1, Used: true, Name: "new.bin", Size: 4444, Mtime: 20},
		{Parent: 1, Used: true, Name: "keep.bin", Size: 2222, Mtime: 11},
	})
	newTree.ntfs = true
	wm2 := IndexWatermark{Position: 200, Identity: 0xAA55}
	if _, err := cache.SaveWatermark(vol, newTree, wm2); err != nil {
		t.Fatalf("save v2 while v1 is mapped failed: %v", err)
	}

	retiredBefore := listRetiredFiles(t, cacheDir)
	t.Logf("retired files while old reader is alive: %v", retiredBefore)

	// Old mapped reader must keep reading v1 intact without crashing or seeing v2.
	oldIdx, ok := oldLoaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "docs", "old.bin"))
	if !ok || oldLoaded.Scan.Tree.SizeOf(oldIdx) != 1111 {
		t.Fatalf("old mapped reader lost v1 data: ok=%v", ok)
	}
	if _, ok := oldLoaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "docs", "new.bin")); ok {
		t.Fatal("old mapped reader saw v2 data")
	}
	if oldLoaded.Scan.Tree.SizeOf(0) != 3333 {
		t.Fatalf("old mapped reader total size = %d, want 3333", oldLoaded.Scan.Tree.SizeOf(0))
	}

	// New Load must see v2 mapped from the replaced base path.
	newLoaded, err := cache.Load(vol)
	if err != nil {
		t.Fatalf("load v2: %v", err)
	}
	if newLoaded.Scan.Tree.base == nil {
		t.Fatal("v2 was not mapped on Windows")
	}
	defer newLoaded.Scan.Tree.base.mapped.close()
	if newLoaded.Watermark() != wm2 || !newLoaded.Scan.Tree.ntfs {
		t.Fatalf("v2 watermark/ntfs mismatch: %+v ntfs=%v", newLoaded.DiskIndexMetadata, newLoaded.Scan.Tree.ntfs)
	}
	newIdx, ok := newLoaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "docs", "new.bin"))
	if !ok || newLoaded.Scan.Tree.SizeOf(newIdx) != 4444 {
		t.Fatalf("v2 missing new.bin: ok=%v", ok)
	}
	if _, ok := newLoaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "docs", "old.bin")); ok {
		t.Fatal("v2 resurrected old.bin")
	}

	// Also verify PruneOrphans tolerates a locked retired file (e.g. on
	// filesystems where DeleteFile cannot unlink an open retired file) and
	// deletes it once released.
	lockedRetired := basePath + ".retired-fedcba9876543210"
	diskCacheWrite(t, lockedRetired, []byte("retired-in-use"))
	lockedPtr, err := windows.UTF16PtrFromString(lockedRetired)
	if err != nil {
		t.Fatal(err)
	}
	lockedHandle, err := windows.CreateFile(
		lockedPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("lock retired fixture: %v", err)
	}
	defer func() {
		if lockedHandle != 0 {
			_ = windows.CloseHandle(lockedHandle)
		}
	}()

	// Pruning while old reader and locked retired file are still alive must
	// succeed without error (busy retired files stay until released, while v1's
	// historical coverage sidecar is GC'd).
	if n, err := cache.PruneOrphans(vol); err != nil || n != 0 {
		t.Fatalf("PruneOrphans while old reader alive: n=%d err=%v", n, err)
	}
	if covs := listCoverageFiles(t, cacheDir); len(covs) != 1 {
		t.Fatalf("expected only v2 coverage after prune, got %v", covs)
	}
	if _, err := os.Lstat(lockedRetired); err != nil {
		t.Fatalf("locked retired file should remain until released: %v", err)
	}

	// Once old reader and lock handle close, PruneOrphans removes every retired file.
	oldLoaded.Scan.Tree.base.mapped.close()
	_ = windows.CloseHandle(lockedHandle)
	lockedHandle = 0
	if n, err := cache.PruneOrphans(vol); err != nil || n != 0 {
		t.Fatalf("PruneOrphans after old reader closed: n=%d err=%v", n, err)
	}
	if retiredAfter := listRetiredFiles(t, cacheDir); len(retiredAfter) != 0 {
		t.Fatalf("retired file not pruned after old reader closed: %v", retiredAfter)
	}
}

func TestWindowsMappedHelpersZeroCopyMatchAndOffsets(t *testing.T) {
	cache, vol, tree := diskCacheFixture(t)
	// Add duplicate filenames in two folders to verify deduplicated name-pool scan.
	if !tree.UpsertFileWithMtime(filepath.Join(vol.Mount, "project", "node_modules", "shared.log"), 12, 1) ||
		!tree.UpsertFileWithMtime(filepath.Join(vol.Mount, "project", "shared.log"), 34, 2) {
		t.Fatal("fixture upsert failed")
	}
	if _, err := cache.Save(vol, tree, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loaded.Scan.Tree.base.mapped.close)

	base := loaded.Scan.Tree.base
	if base == nil {
		t.Fatal("expected mapped base on Windows")
	}
	idx1, ok := loaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "project", "shared.log"))
	if !ok {
		t.Fatal("missing project/shared.log")
	}
	idx2, ok := loaded.Scan.Tree.FindNodeByPath(filepath.Join(vol.Mount, "project", "node_modules", "shared.log"))
	if !ok {
		t.Fatal("missing node_modules/shared.log")
	}
	if base.nameOff(idx1) != base.nameOff(idx2) {
		t.Fatalf("expected deduplicated name offset for shared.log, got %d vs %d", base.nameOff(idx1), base.nameOff(idx2))
	}
	if !base.matchName(idx1, func(b []byte) bool { return bytes.Equal(b, []byte("shared.log")) }) {
		t.Fatal("matchName failed to match shared.log")
	}
	if base.matchName(idx1, func(b []byte) bool { return bytes.Equal(b, []byte("other")) }) {
		t.Fatal("matchName falsely matched other")
	}
	offsets := base.matchingNameOffsets(func(b []byte) bool {
		return strings.HasSuffix(string(b), ".log")
	})
	if len(offsets) != 1 {
		t.Fatalf("expected 1 matching deduplicated offset, got %v", offsets)
	}
	if _, ok := offsets[base.nameOff(idx1)]; !ok {
		t.Fatalf("matchingNameOffsets missed offset %d", base.nameOff(idx1))
	}
	if none := base.matchingNameOffsets(func(b []byte) bool { return bytes.Equal(b, []byte("no-such-name")) }); none != nil {
		t.Fatalf("expected nil map when nothing matches, got %v", none)
	}
}

func TestWindowsPersistIncrementalWatermarkUsesOverridesFastPath(t *testing.T) {
	cache, vol, tree := overrideFixture(t, 2000, 10)
	tree.ntfs = true
	wm1 := IndexWatermark{Position: 50, Identity: 0x1234}
	if _, err := cache.SaveWatermark(vol, tree, wm1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	if loaded.Scan.Tree.base == nil {
		t.Fatal("base not mapped")
	}
	for i := range 10 {
		if !loaded.Scan.Tree.UpsertFileWithMtime(filepath.Join(vol.Mount, "d"+strconv.Itoa(i), "fast.bin"), 4096, 88) {
			t.Fatal("upsert failed")
		}
	}
	basePath, _ := cache.Paths(vol)
	baseSize := int64(len(diskCacheRead(t, basePath)))
	wm2 := IndexWatermark{Position: 60, Identity: 0x1234}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := cache.PersistIncrementalWatermark(vol, loaded.Scan.Tree, wm2)
	runtime.ReadMemStats(&after)
	if err != nil || !res.Delta || res.Watermark() != wm2 {
		t.Fatalf("PersistIncrementalWatermark failed: %+v err=%v", res, err)
	}
	if alloc := int64(after.TotalAlloc - before.TotalAlloc); alloc >= baseSize {
		t.Fatalf("PersistIncrementalWatermark allocated %d bytes for %d-byte base (missed persistOverrides fast path)", alloc, baseSize)
	}
	reloaded, err := cache.Load(vol)
	if err != nil || !reloaded.DeltaApplied || reloaded.Watermark() != wm2 || !reloaded.Scan.Tree.ntfs {
		t.Fatalf("reloaded delta wrong: %+v err=%v", reloaded, err)
	}
	t.Cleanup(reloaded.Scan.Tree.base.mapped.close)
}

func abandonedWindowsMappedHandle(t *testing.T, cache *DiskIndexCache, v VolumeID) windows.Handle {
	t.Helper()
	loaded, err := cache.Load(v)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Scan.Tree.base.mapped.handle
}

func waitWindowsHandleClosed(t *testing.T, h windows.Handle) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		var fi windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("unreachable Windows mapping owner did not release its file handle")
}

func TestWindowsMappedOwnerReleasesResourcesAfterLastReader(t *testing.T) {
	cache, v, tree := diskCacheFixture(t)
	if _, err := cache.Save(v, tree, 1); err != nil {
		t.Fatal(err)
	}
	h := abandonedWindowsMappedHandle(t, cache, v)
	waitWindowsHandleClosed(t, h)
}

func retainedWindowsMappedChildren(t *testing.T, cache *DiskIndexCache, v VolumeID) (treeChildView, windows.Handle) {
	t.Helper()
	loaded, err := cache.Load(v)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Scan.Tree.childList(0), loaded.Scan.Tree.base.mapped.handle
}

func exerciseRetainedWindowsMappedChildren(t *testing.T, cache *DiskIndexCache, v VolumeID) windows.Handle {
	t.Helper()
	view, h := retainedWindowsMappedChildren(t, cache, v)
	expected := view.copy()
	if len(expected) == 0 || view.data == nil {
		t.Fatal("fixture needs mapped children")
	}
	for range 8 {
		runtime.GC()
		time.Sleep(time.Millisecond)
		var fi windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
			t.Fatalf("child reader lost its Windows mapping owner: %v", err)
		}
		if !slices.Equal(view.copy(), expected) {
			t.Fatal("retained child view changed")
		}
		var actual []uint32
		for child := range view.all {
			actual = append(actual, child)
		}
		if !slices.Equal(actual, expected) {
			t.Fatal("retained child iterator changed")
		}
	}
	return h
}

func TestWindowsMappedChildReaderKeepsOwnerUntilReleased(t *testing.T) {
	cache, v, tree := diskCacheFixture(t)
	if _, err := cache.Save(v, tree, 1); err != nil {
		t.Fatal(err)
	}
	h := exerciseRetainedWindowsMappedChildren(t, cache, v)
	waitWindowsHandleClosed(t, h)
}

func TestWindowsSpillMappingRoundTrip(t *testing.T) {
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volDir := diskCacheVolumeDir(t)
	vol := VolumeFromMountPointWithLabel(volDir, "SpillWin")
	entries := []TreeIndexEntry{
		{Parent: 0, Name: "docs", IsDir: true, Used: true},
		{Parent: 1, Name: "readme.txt", Used: true, Size: 128, Mtime: 55},
	}
	spillPath := filepath.Join(t.TempDir(), "spill.bin")
	f, err := os.Create(spillPath)
	if err != nil {
		t.Fatal(err)
	}
	var nameBytes uint64
	for _, entry := range entries {
		var hdr [19]byte
		binary.LittleEndian.PutUint32(hdr[0:4], entry.Parent)
		if entry.IsDir {
			hdr[4] = 1
		}
		binary.LittleEndian.PutUint32(hdr[5:9], uint32(entry.Mtime))
		binary.LittleEndian.PutUint64(hdr[9:17], entry.Size)
		binary.LittleEndian.PutUint16(hdr[17:19], uint16(len(entry.Name)))
		if _, err := f.Write(append(hdr[:], []byte(entry.Name)...)); err != nil {
			f.Close()
			t.Fatal(err)
		}
		nameBytes += 2 + uint64(len(entry.Name))
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	spill := platform.OpenMacWalkSpill(spillPath, uint64(len(entries)), nameBytes)
	defer spill.Remove()

	built, err := BuildMacWalkSpillIndexWatermark(cache, vol, "SpillWin", spill, nil, IndexWatermark{Position: 7, Identity: 99})
	if err != nil {
		t.Fatalf("BuildMacWalkSpillIndexWatermark failed on Windows: %v", err)
	}
	t.Cleanup(built.Tree.base.mapped.close)
	if built.Tree.base == nil || built.FileCount != 1 || built.TotalSize != 128 {
		t.Fatalf("unexpected spill result: %+v", built)
	}
}

func listRetiredFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if _, ok := diskIndexRetiredName(e.Name()); ok {
			out = append(out, e.Name())
		}
	}
	return out
}

func listCoverageFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".coverage-") && strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	return out
}
