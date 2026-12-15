package diskindex

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func diskPruneCache(t *testing.T) (*DiskIndexCache, string) {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	c, e := NewDiskIndexCache(root)
	if e != nil {
		t.Fatal(e)
	}
	return c, root
}
func diskPruneGroup(t *testing.T, c *DiskIndexCache, mount string, age time.Duration) []string {
	t.Helper()
	base, delta := c.Paths(VolumeFromMountPoint(mount))
	paths := []string{base, delta, diskIndexCoveragePath(base, 1), diskIndexCoveragePath(delta, 2)}
	for _, p := range paths {
		diskCacheWrite(t, p, []byte("stub"))
		when := time.Now().Add(-age)
		if e := os.Chtimes(p, when, when); e != nil {
			t.Fatal(e)
		}
	}
	return paths
}
func diskPruneAssert(t *testing.T, paths []string, exists bool) {
	t.Helper()
	for _, p := range paths {
		_, e := os.Lstat(p)
		if exists && e != nil {
			t.Fatalf("must retain %s: %v", p, e)
		}
		if !exists && !errors.Is(e, os.ErrNotExist) {
			t.Fatalf("must remove %s: %v", p, e)
		}
	}
}

func TestDiskIndexCachePruneOrphansPairsAndKeepsActive(t *testing.T) {
	c, _ := diskPruneCache(t)
	mount, e := filepath.EvalSymlinks(diskCacheVolumeDir(t))
	if e != nil {
		t.Fatal(e)
	}
	nested := filepath.Join(mount, "nested")
	if e = os.Mkdir(nested, 0700); e != nil {
		t.Fatal(e)
	}
	keep := VolumeFromMountPoint(mount)
	active := diskPruneGroup(t, c, mount, 90*24*time.Hour)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(active[0], 0644); err != nil {
			t.Fatal(err)
		}
	}
	covered := diskPruneGroup(t, c, nested, 0)
	stale := diskPruneGroup(t, c, filepath.Join(diskCacheVolumeDir(t), "unmounted"), 31*24*time.Hour)
	unknown := diskPruneGroup(t, c, filepath.Join(mount, "not-mounted"), 0)
	fresh := diskPruneGroup(t, c, diskCacheVolumeDir(t), 29*24*time.Hour)
	future := diskPruneGroup(t, c, diskCacheVolumeDir(t), -24*time.Hour)
	n, e := c.PruneOrphans(keep)
	if e != nil || n != 2 {
		t.Fatalf("prune: %d %v", n, e)
	}
	diskPruneAssert(t, active, true)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(active[0])
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("active index permissions: %v %v", info, err)
		}
	}
	diskPruneAssert(t, covered, false)
	diskPruneAssert(t, stale, false)
	diskPruneAssert(t, unknown, true)
	diskPruneAssert(t, fresh, true)
	diskPruneAssert(t, future, true)
	n, e = c.PruneOrphans(keep)
	if e != nil || n != 0 {
		t.Fatalf("prune not idempotent: %d %v", n, e)
	}
}

func TestDiskIndexCachePruneStrictNamesAndNoLinks(t *testing.T) {
	c, root := diskPruneCache(t)
	keepMount, e := filepath.EvalSymlinks(diskCacheVolumeDir(t))
	if e != nil {
		t.Fatal(e)
	}
	keep := VolumeFromMountPoint(keepMount)
	old := time.Now().Add(-90 * 24 * time.Hour)
	invalidNames := []string{"scan-index-.bin", "scan-index-zz.bin", "scan-index-abc.bin", "scan-index-2F.bin", "scan-index-ff.bin", "scan-index-72656c6174697665.bin", "scan-index-2f612f2e2e2f62.bin", "scan-index-2f00.bin", "scan-index-2f.delta.bin", "unrelated.bin"}
	for _, name := range invalidNames {
		p := filepath.Join(root, name)
		diskCacheWrite(t, p, []byte("keep"))
		if e = os.Chtimes(p, old, old); e != nil {
			t.Fatal(e)
		}
	}
	outside := filepath.Join(t.TempDir(), "target")
	diskCacheWrite(t, outside, []byte("outside"))
	linkedBase, _ := c.Paths(VolumeFromMountPoint(filepath.Join(diskCacheVolumeDir(t), "linked-base")))
	if e = os.Symlink(outside, linkedBase); e != nil {
		t.Skipf("symlinks unavailable: %v", e)
	}
	paired := diskPruneGroup(t, c, filepath.Join(diskCacheVolumeDir(t), "paired"), 90*24*time.Hour)
	if e = os.Remove(paired[1]); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(outside, paired[1]); e != nil {
		t.Fatal(e)
	}
	linkedMount := filepath.Join(keepMount, "link")
	target, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(target, linkedMount); e != nil {
		t.Fatal(e)
	}
	mountLinkGroup := diskPruneGroup(t, c, linkedMount, 0)
	n, e := c.PruneOrphans(keep)
	if e != nil || n != 0 {
		t.Fatalf("unsafe prune: %d %v", n, e)
	}
	for _, name := range invalidNames {
		diskPruneAssert(t, []string{filepath.Join(root, name)}, true)
	}
	diskPruneAssert(t, []string{outside, linkedBase}, true)
	diskPruneAssert(t, paired, true)
	diskPruneAssert(t, mountLinkGroup, true)
	if string(diskCacheRead(t, outside)) != "outside" {
		t.Fatal("followed link target")
	}
	// Redirecting the cache root itself or any ancestor is not cleanup authority.
	link := filepath.Join(t.TempDir(), "cache-link")
	if e = os.Symlink(root, link); e != nil {
		t.Fatal(e)
	}
	redirected, e := NewDiskIndexCache(link)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = redirected.PruneOrphans(keep); e == nil {
		t.Fatal("redirected root accepted")
	}
	if e = os.Mkdir(filepath.Join(root, "child"), 0700); e != nil {
		t.Fatal(e)
	}
	redirected, e = NewDiskIndexCache(filepath.Join(link, "child"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = redirected.PruneOrphans(keep); e == nil {
		t.Fatal("redirected root ancestor accepted")
	}
	if _, e = c.PruneOrphans(VolumeID{}); e == nil {
		t.Fatal("unknown active mount accepted")
	}
}

func TestDiskIndexCachePruneDifferentDeviceIsNotCovered(t *testing.T) {
	// /dev/shm is a disposable second-device fixture on Linux, not a user cache.
	// Native platforms without it still exercise unknown-device rejection above.
	other, e := os.MkdirTemp("/dev/shm", "quickcleaner-cache-prune-")
	if e != nil {
		t.Skip("no disposable second filesystem")
	}
	t.Cleanup(func() { os.RemoveAll(other) })
	if diskIndexSamePhysicalDevice(other, string(filepath.Separator)) {
		t.Skip("no distinct device")
	}
	c, _ := diskPruneCache(t)
	active := diskPruneGroup(t, c, string(filepath.Separator), 90*24*time.Hour)
	files := diskPruneGroup(t, c, other, 0)
	n, e := c.PruneOrphans(VolumeFromMountPoint(string(filepath.Separator)))
	if e != nil || n != 0 {
		t.Fatalf("cross-device subset pruned: %d %v", n, e)
	}
	diskPruneAssert(t, active, true)
	diskPruneAssert(t, files, true)
}

func TestDiskIndexCachePruneMountKeyValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mount-path fixture; the disk index cache is a macOS product path")
	}
	for _, mount := range []string{string(filepath.Separator), t.TempDir(), filepath.Join(t.TempDir(), "中文 mount")} {
		name := "scan-index-" + hex.EncodeToString([]byte(mount)) + ".bin"
		got, ok := diskIndexMountFromName(name)
		if !ok || got != mount {
			t.Fatalf("mount key %q: %q %v", name, got, ok)
		}
	}
}

func TestDiskIndexPruneOldTemporaryFiles(t *testing.T) {
	c, root := diskPruneCache(t)
	old := filepath.Join(root, "scan-index-"+hex.EncodeToString([]byte(root))+".bin.tmp")
	fresh := filepath.Join(root, ".scan-index-123.tmp")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	when := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(old, when, when); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PruneOrphans(VolumeFromMountPoint(root)); err != nil {
		t.Fatal(err)
	}
	diskPruneAssert(t, []string{old}, false)
	diskPruneAssert(t, []string{fresh}, true)
}

func TestDiskIndexCachePruneRemovesStaleActiveCoverageSidecars(t *testing.T) {
	c, root := diskPruneCache(t)
	mount, err := filepath.EvalSymlinks(diskCacheVolumeDir(t))
	if err != nil {
		t.Fatal(err)
	}
	vol := VolumeFromMountPointWithLabel(mount, "ActiveVol")
	tree := NewSizeTree(vol, []TreeIndexEntry{
		{Used: true, IsDir: true, Name: "ActiveVol"},
		{Parent: 0, Used: true, IsDir: true, Name: "dir"},
		{Parent: 1, Used: true, Name: "a.bin", Size: 100, Mtime: 1},
	})
	if _, err := c.Save(vol, tree, 1); err != nil {
		t.Fatal(err)
	}
	base, delta := c.Paths(vol)
	baseCov1 := diskIndexCoveragePath(base, cacheU64(diskCacheRead(t, base), 72))

	// Two incremental updates produce two distinct delta coverage sidecars; the
	// first becomes unreferenced once the second delta publishes.
	loaded, err := c.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	t1 := loaded.Scan.Tree.Clone()
	if !t1.UpsertFileWithMtime(filepath.Join(mount, "dir", "b.bin"), 200, 2) {
		t.Fatal("upsert b.bin")
	}
	if _, err := c.PersistIncremental(vol, t1, 2); err != nil {
		t.Fatal(err)
	}
	deltaCov1 := diskIndexCoveragePath(delta, cacheU64(diskCacheRead(t, delta), 100))

	t2 := t1.Clone()
	if !t2.UpsertFileWithMtime(filepath.Join(mount, "dir", "c.bin"), 300, 3) {
		t.Fatal("upsert c.bin")
	}
	if _, err := c.PersistIncremental(vol, t2, 3); err != nil {
		t.Fatal(err)
	}
	deltaCov2 := diskIndexCoveragePath(delta, cacheU64(diskCacheRead(t, delta), 100))
	if deltaCov1 == deltaCov2 {
		t.Fatal("expected distinct delta coverage checksums")
	}

	// PruneOrphans must GC stale deltaCov1 while preserving active baseCov1 & deltaCov2.
	if n, err := c.PruneOrphans(vol); err != nil || n != 0 {
		t.Fatalf("PruneOrphans after deltas: n=%d err=%v", n, err)
	}
	diskPruneAssert(t, []string{base, delta, baseCov1, deltaCov2}, true)
	diskPruneAssert(t, []string{deltaCov1}, false)
	check1, err := c.Load(vol)
	if err != nil || !check1.DeltaApplied || check1.LastEventID != 3 {
		t.Fatalf("active cache damaged after delta coverage GC: %+v err=%v", check1, err)
	}
	if check1.Scan.Tree.base != nil {
		t.Cleanup(check1.Scan.Tree.base.mapped.close)
	}

	// Full Save publishes baseCov2 and removes delta; PruneOrphans must GC baseCov1 and deltaCov2.
	if _, err := c.Save(vol, t2, 4); err != nil {
		t.Fatal(err)
	}
	baseCov2 := diskIndexCoveragePath(base, cacheU64(diskCacheRead(t, base), 72))
	if baseCov1 == baseCov2 {
		t.Fatal("expected distinct base coverage checksums")
	}
	// Also stage an unmapped retired sibling file to confirm PruneOrphans cleans it.
	retired := filepath.Join(root, filepath.Base(base)+".retired-0123456789abcdef")
	diskCacheWrite(t, retired, []byte("retired"))

	if n, err := c.PruneOrphans(vol); err != nil || n != 0 {
		t.Fatalf("PruneOrphans after full Save: n=%d err=%v", n, err)
	}
	diskPruneAssert(t, []string{base, baseCov2}, true)
	diskPruneAssert(t, []string{baseCov1, deltaCov2, retired}, false)
	check2, err := c.Load(vol)
	if err != nil || check2.LastEventID != 4 {
		t.Fatalf("active cache damaged after base coverage GC: %+v err=%v", check2, err)
	}
	if check2.Scan.Tree.base != nil {
		t.Cleanup(check2.Scan.Tree.base.mapped.close)
	}
}

func TestDiskIndexCachePruneSkipsPublishingVolumes(t *testing.T) {
	c, _ := diskPruneCache(t)
	keep := shortTestVolume('P')
	base, delta := c.Paths(keep)
	// Coverage is published before its index, so neither header exists yet.
	publishing := []string{diskIndexCoveragePath(base, 1), diskIndexCoveragePath(delta, 2)}
	for _, path := range publishing {
		diskCacheWrite(t, path, []byte("pending"))
	}
	orphan := diskPruneGroup(t, c, shortTestVolume('Q').Mount, 31*24*time.Hour)
	retired := orphan[0] + ".retired-0123456789abcdef"
	diskCacheWrite(t, retired, []byte("retired"))
	orphan = append(orphan, retired)
	free := diskPruneGroup(t, c, shortTestVolume('Z').Mount, 31*24*time.Hour)
	var held []*platform.FileLock
	for _, path := range []string{base, orphan[0]} {
		lock, ok, err := platform.AcquireFileLock(path + ".lock")
		if err != nil || !ok {
			t.Fatalf("hold writer lock: %v", err)
		}
		t.Cleanup(func() { _ = lock.Close() })
		held = append(held, lock)
	}
	if n, err := c.PruneOrphans(keep); err != nil || n != 1 {
		t.Fatalf("prune while publishing: n=%d err=%v", n, err)
	}
	diskPruneAssert(t, free, false)
	diskPruneAssert(t, publishing, true)
	diskPruneAssert(t, orphan, true)
	for _, lock := range held {
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.Stat(orphan[0] + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := c.PruneOrphans(keep); err != nil || n != 1 {
		t.Fatalf("prune after release: n=%d err=%v", n, err)
	}
	diskPruneAssert(t, publishing, false)
	diskPruneAssert(t, orphan, false)
	after, err := os.Stat(orphan[0] + ".lock")
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("prune removed or replaced the writer lock: %v", err)
	}
}
