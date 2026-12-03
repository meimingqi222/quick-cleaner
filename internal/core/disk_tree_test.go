package core

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

func fixtureSizeTree(root string) *SizeTree {
	return NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Size: 0, Used: true, Mtime: 0},
		{Parent: 0, Name: "a.txt", IsDir: false, Size: 100, Used: true, Mtime: 1},
		{Parent: 0, Name: "proj", IsDir: true, Size: 0, Used: true, Mtime: 0},
		{Parent: 2, Name: "b.txt", IsDir: false, Size: 200, Used: true, Mtime: 2},
		{Parent: 2, Name: "src", IsDir: true, Size: 0, Used: true, Mtime: 0},
		{Parent: 4, Name: "c.txt", IsDir: false, Size: 300, Used: true, Mtime: 3},
		{Parent: 4, Name: "d.txt", IsDir: false, Size: 400, Used: true, Mtime: 4},
		{Parent: 0, Name: "other", IsDir: true, Size: 0, Used: true, Mtime: 0},
		{Parent: 7, Name: "e.txt", IsDir: false, Size: 500, Used: true, Mtime: 5},
	})
}
func TestHardLinkParentSurvivesRecompute(t *testing.T) {
	tree := fixtureSizeTree(t.TempDir())
	before := tree.SizeOf(2)
	tree.NoteExtraParent(1, 2)
	tree.RecomputeAggregates()
	if tree.SizeOf(2) != before+100 || tree.FileCountOf(2) != 4 {
		t.Fatalf("extra parent lost: size=%d files=%d before=%d", tree.SizeOf(2), tree.FileCountOf(2), before)
	}
	again := tree.Clone()
	again.RecomputeAggregates()
	if again.SizeOf(2) != tree.SizeOf(2) {
		t.Fatal("clone dropped extra hard-link parent")
	}
}

func TestSizeTreeDomainAndIncrementalPort(t *testing.T) {
	root := t.TempDir()
	tree := fixtureSizeTree(root)
	if tree.SizeOf(0) != 1500 || tree.FileCountOf(0) != 5 || tree.CountUsedDirs() != 4 || tree.CountUsedFiles() != 5 {
		t.Fatal(tree.Children(0))
	}
	children := tree.Children(0)
	if children[0].Name != "proj" || children[0].OwnSize != 200 || children[0].Size != 900 {
		t.Fatal(children)
	}
	file := filepath.Join(root, "proj", "b.txt")
	if !tree.UpsertFile(file, 250) {
		t.Fatal("upsert")
	}
	idx, ok := tree.FindNodeByPath(file)
	if !ok || idx != 3 || tree.SizeOf(0) != 1550 || len(tree.CompactEntries()) != 9 {
		t.Fatal(idx, tree.SizeOf(0))
	}
	tree.RemoveSubtreeInplace(2)
	sub := NewSizeTree(VolumeFromMountPoint(filepath.Join(root, "proj")), []TreeIndexEntry{
		{Parent: 0, Name: "proj", IsDir: true, Used: true},
		{Parent: 0, Name: "f.txt", Size: 999, Used: true, Mtime: 9},
	})
	tree.AppendSubtree(0, sub, "proj")
	tree.RebuildChildArrays()
	if tree.SizeOf(0) != 1599 || tree.FileCountOf(0) != 3 {
		t.Fatal(tree.SizeOf(0), tree.FileCountOf(0))
	}
	tree.RecomputeAggregates()
	if tree.SizeOf(0) != 1599 || tree.FileCountOf(0) != 3 {
		t.Fatal("recompute mismatch")
	}
	if _, ok := tree.FindNodeByPath(filepath.Join(root, "proj", "f.txt")); !ok {
		t.Fatal("replacement missing")
	}
	tree.RemoveSubtreeInplace(999)
	if tree.SizeOf(0) != 1599 {
		t.Fatal("invalid removal changed totals")
	}
	restored := NewSizeTree(tree.Volume(), tree.CompactEntries())
	if restored.SizeOf(0) != 1599 || restored.CountUsedFiles() != 3 {
		t.Fatal("compact roundtrip")
	}
	tree.SetDirTotals(0, 10, 2)
	if tree.SizeOf(0) != 10 {
		t.Fatal("root totals double counted")
	}
}

func TestSizeTreeSearchOrderingCancellationAndDepth(t *testing.T) {
	root := t.TempDir()
	tree := fixtureSizeTree(root)
	if hits := tree.Search("B.TXT", 16); len(hits) != 1 || hits[0].Name != "b.txt" {
		t.Fatal(hits)
	}
	if hits := tree.Search("*.txt", 2); len(hits) != 2 || hits[0].Name != "b.txt" || hits[1].Name != "a.txt" {
		t.Fatal(hits)
	}
	if hits := tree.Search("", 2); len(hits) != 2 || hits[0].Size != 1500 || hits[1].Size != 900 {
		t.Fatal(hits)
	}
	if got := tree.LargestFiles(2); len(got) != 2 || got[0].Name != "e.txt" || got[1].Name != "d.txt" {
		t.Fatal(got)
	}
	if len(tree.Search("*", 0)) != 0 || len(tree.LargestFiles(0)) != 0 {
		t.Fatal("zero limit")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if len(tree.SearchCancellable(ctx, "", 10)) != 0 || len(tree.SearchCancellable(ctx, "*", 10)) != 0 {
		t.Fatal("cancel")
	}
	// Indexed max depth is relative to traversed directories: direct files are
	// included at depth zero, as in the Rust index method.
	if got := tree.CollectSubtreeFiles(0, 0, 0, math.MaxUint64); len(got) != 1 {
		t.Fatal(got)
	}
	if got := tree.CollectSubtreeFiles(0, 1, 0, math.MaxUint64); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestSizeTreeBatchCacheReuseAndAliasRepair(t *testing.T) {
	root := t.TempDir()
	entries := []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Used: true},
		{Parent: 0, Name: "wide", IsDir: true, Used: true},
	}
	for i := 0; i < 256; i++ {
		entries = append(entries, TreeIndexEntry{Parent: 1, Name: fmt.Sprint("file", i), Used: true})
	}
	tree := NewSizeTree(VolumeFromMountPoint(root), entries)
	for i := 0; i < 128; i++ {
		path := filepath.Join(root, "wide", fmt.Sprint("file", i))
		if !tree.UpsertFileWithMtime(path, 10, 100) {
			t.Fatal(path)
		}
		idx, ok := tree.FindNodeByPath(path)
		if !ok || idx != uint32(i+2) || len(tree.entries) != 258 || len(tree.childNames) != 2 {
			t.Fatal("metadata update invalidated stable slots/cache")
		}
	}
	for i := 128; i < 256; i++ {
		path := filepath.Join(root, "wide", fmt.Sprint("file", i))
		idx, _ := tree.FindNodeByPath(path)
		tree.RemoveSubtreeInplace(idx)
		if len(tree.childNames) != 2 {
			t.Fatal("removal discarded directory cache")
		}
		if _, ok := tree.FindNodeByPath(path); ok {
			t.Fatal("ghost")
		}
		if !tree.UpsertFileWithMtime(path, 20, 200) || len(tree.childNames) != 2 {
			t.Fatal("append discarded directory cache")
		}
	}
	if tree.SizeOf(0) != 3840 || tree.FileCountOf(0) != 256 {
		t.Fatal(tree.SizeOf(0), tree.FileCountOf(0))
	}
	if !tree.UpsertFile(filepath.Join(root, "wide", "FILE0"), 3) {
		t.Fatal("case rename")
	}
	idx, _ := tree.FindNodeByPath(filepath.Join(root, "wide", "file0"))
	if tree.PathOf(idx) != filepath.Join(root, "wide", "FILE0") || tree.SizeOf(0) != 3833 {
		t.Fatal(tree.PathOf(idx), tree.SizeOf(0))
	}
	alias := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Used: true},
		{Parent: 0, Name: "Notes", IsDir: true, Used: true},
		{Parent: 1, Name: "old", Size: 4, Used: true},
		{Parent: 0, Name: "notes", Size: 7, Used: true},
	})
	if idx, _ := alias.FindNodeByPath(filepath.Join(root, "NOTES")); idx != 1 {
		t.Fatal(idx)
	}
	alias.RemoveSubtreeInplace(1)
	if idx, _ := alias.FindNodeByPath(filepath.Join(root, "NOTES")); idx != 3 {
		t.Fatal("alias repair", idx)
	}
	if _, ok := alias.FindNodeByPath(filepath.Join(root, "Notes", "old")); ok {
		t.Fatal("stale descendant")
	}
}

func TestSizeTreeBrokenPathsAndCoverage(t *testing.T) {
	root := t.TempDir()
	tree := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Used: true},
		{Parent: 1, Name: "orphan", IsDir: true, Used: true},
		{Parent: 99, Name: "broken", IsDir: true, Used: true},
	})
	if tree.PathOf(1) != "" || tree.PathOf(2) != "" {
		t.Fatal("invented paths")
	}
	entries := []TreeIndexEntry{{Parent: 0, Name: root, IsDir: true, Used: true}}
	for i := 1; i <= 600; i++ {
		entries = append(entries, TreeIndexEntry{Parent: uint32(i - 1), Name: fmt.Sprint("d", i), IsDir: true, Used: true})
	}
	deep := NewSizeTree(VolumeFromMountPoint(root), entries)
	if deep.PathOf(600) != "" || deep.PathOf(10) == "" {
		t.Fatal("depth guard")
	}
	tree = fixtureSizeTree(root)
	blocked := filepath.Join(root, "proj", "cloud")
	tree.SetBlockedSubtrees([]string{blocked})
	if tree.CoversSubtree(root) || tree.CoversSubtree(filepath.Join(root, "proj")) || tree.CoversSubtree(blocked) || tree.CoversSubtree(filepath.Join(root, "missing")) || !tree.CoversSubtree(filepath.Join(root, "other")) {
		t.Fatal("coverage")
	}
	if _, ok := tree.FindNodeByPath(filepath.Join(filepath.Dir(root), "elsewhere", "a.txt")); ok {
		t.Fatal("cross-mount hit")
	}
}

func TestSizeTreeCloneSnapshotAndScanResult(t *testing.T) {
	root := t.TempDir()
	volume := VolumeFromMountPointWithLabel(root, "disk")
	tree := SizeTreeFromSnapshot(volume, []TreeSnapshotEntry{{filepath.Join(root, "dir", "a"), false, 10, 99}, {root, true, 0, 0}, {filepath.Join(root, "dir"), true, 0, 0}, {filepath.Join(root, "missing", "b"), false, 999, 0}})
	if tree.SizeOf(0) != 10 || tree.FileCountOf(0) != 1 || tree.NameOf(0) != "disk" {
		t.Fatal(tree.Children(0))
	}
	clone := tree.Clone()
	if !clone.UpsertFile(filepath.Join(root, "dir", "a"), 20) || tree.SizeOf(0) != 10 {
		t.Fatal("clone aliases original")
	}
	result := ScanResult{Volume: volume, Tree: clone, TotalSize: 20, FileCount: 1}
	result.RemovePath(filepath.Join(root, "dir"))
	if result.TotalSize != 0 || result.FileCount != 0 || clone.SizeOf(0) != 0 || tree.SizeOf(0) != 10 {
		t.Fatal(result)
	}
	subRoot := filepath.Join(root, "sub")
	sub := NewSizeTree(VolumeFromMountPoint(subRoot), nil)
	sub.SetBlockedSubtrees([]string{filepath.Join(subRoot, "cloud")})
	tree.AppendSubtree(0, sub, "replacement")
	if tree.CoversSubtree(filepath.Join(root, "replacement")) || tree.CoversSubtree(root) || len(tree.BlockedSubtrees()) != 1 {
		t.Fatal("lost appended coverage metadata")
	}
}

func TestSizeTreeAppendAndCompactRetainSearchSlotOrder(t *testing.T) {
	root := t.TempDir()
	tree := NewSizeTree(VolumeFromMountPoint(root), nil)
	sub := NewSizeTree(VolumeFromMountPoint(filepath.Join(root, "sub")), []TreeIndexEntry{
		{Parent: 0, Name: "sub", IsDir: true, Used: true},
		{Parent: 3, Name: "first.txt", Size: 1, Used: true},
		{Parent: 0, Name: "second.txt", Size: 99, Used: true},
		{Parent: 0, Name: "dir", IsDir: true, Used: true},
	})
	tree.AppendSubtree(0, sub, "sub")
	if hits := tree.Search("*.txt", 1); len(hits) != 1 || hits[0].Name != "first.txt" || hits[0].Path != filepath.Join(root, "sub", "dir", "first.txt") {
		t.Fatal(hits)
	}
	restored := NewSizeTree(tree.Volume(), tree.CompactEntries())
	if hits := restored.Search("*.txt", 1); len(hits) != 1 || hits[0].Name != "first.txt" {
		t.Fatal(hits)
	}
}

func TestHeapAggregatesRollUpOncePerEdge(t *testing.T) {
	tree := NewSizeTree(VolumeFromDriveLetter('C'), []TreeIndexEntry{
		{Name: "C:", IsDir: true, Used: true},
		{Parent: 0, Name: "a", IsDir: true, Used: true},
		{Parent: 1, Name: "b", IsDir: true, Used: true},
		{Parent: 2, Name: "f", Size: 10, Used: true},
		{Parent: 0, Name: "g", Size: 5, Used: true},
		{Parent: 99, Name: "orphan", IsDir: true, Used: true},
		{Parent: 5, Name: "h", Size: 7, Used: true},
		{Parent: 8, Name: "c1", IsDir: true, Used: true},
		{Parent: 7, Name: "c2", IsDir: true, Used: true},
		{Parent: 7, Name: "k", Size: 3, Used: true},
	})
	for _, want := range []struct {
		idx         uint32
		size, files uint64
	}{{0, 15, 2}, {1, 10, 1}, {2, 10, 1}, {5, 7, 1}} {
		if tree.SizeOf(want.idx) != want.size || tree.FileCountOf(want.idx) != want.files {
			t.Fatalf("node %d = %d bytes / %d files, want %d / %d", want.idx, tree.SizeOf(want.idx), tree.FileCountOf(want.idx), want.size, want.files)
		}
	}
	if tree.SizeOf(7) < 3 {
		t.Fatal("a directory in a cycle keeps its own files")
	}
	// Without hard-link parents the build must not walk any ancestor chain:
	// that walk was O(files × depth) and most of the MFT tree time.
	if tree.ancestorGen != 0 {
		t.Fatal("aggregation walked per-file ancestor chains")
	}
}

func TestLargestFilesSkipsProtectedWithoutStarvingTheList(t *testing.T) {
	root := t.TempDir()
	tree := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Used: true},
		{Parent: 0, Name: "pagefile.sys", Size: 10000, Used: true},
		{Parent: 0, Name: "hiberfil.sys", Size: 9000, Used: true},
		{Parent: 0, Name: "movie.mp4", Size: 100, Used: true},
		{Parent: 0, Name: "archive.zip", Size: 200, Used: true},
	})
	got := tree.LargestFiles(2)
	if len(got) != 2 || got[0].Name != "archive.zip" || got[1].Name != "movie.mp4" {
		t.Fatalf("largest files=%+v, want user files rather than pagefile/hiberfil", got)
	}
	var sawPagefile bool
	for _, n := range tree.Children(0) {
		if n.Name == "pagefile.sys" {
			sawPagefile = true
		}
	}
	if !sawPagefile {
		t.Fatal("directory tree hid protected file")
	}
}

func TestLargestFilesHidesWhitelistSubtreeNotLocalSystemName(t *testing.T) {
	prev := CurrentWhitelist()
	t.Cleanup(func() { ReloadWhitelist(prev) })
	ReloadWhitelist(nil)
	root := t.TempDir()
	secret := filepath.Join(root, "secret")
	if _, ok := AddWhitelist(secret); !ok {
		t.Fatal("whitelist")
	}
	tree := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
		{Parent: 0, Name: root, IsDir: true, Used: true},
		{Parent: 0, Name: "secret", IsDir: true, Used: true},
		{Parent: 1, Name: "huge.bin", Size: 10000, Used: true},
		{Parent: 0, Name: "System", IsDir: true, Used: true},
		{Parent: 3, Name: "local.bin", Size: 5000, Used: true},
		{Parent: 0, Name: "movie.mp4", Size: 100, Used: true},
	})
	got := tree.LargestFiles(3)
	if len(got) != 2 || got[0].Name != "local.bin" || got[1].Name != "movie.mp4" {
		t.Fatalf("largest files=%+v, want local System file and movie, not whitelist subtree", got)
	}
}

func TestLargestFilesHidesMacPrefixSubtrees(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macPrefixes are darwin policy")
	}
	tree := NewSizeTree(VolumeFromMountPoint("/"), []TreeIndexEntry{
		{Name: "/", IsDir: true, Used: true},
		{Parent: 0, Name: "System", IsDir: true, Used: true},
		{Parent: 1, Name: "huge.bin", Size: 10000, Used: true},
		{Parent: 0, Name: "Users", IsDir: true, Used: true},
		{Parent: 3, Name: "movie.mp4", Size: 100, Used: true},
	})
	got := tree.LargestFiles(2)
	if len(got) != 1 || got[0].Name != "movie.mp4" {
		t.Fatalf("largest files=%+v, want movie only", got)
	}
}

func TestLargestFilesHidesWindowsManagedSubtrees(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows install-location policy")
	}
	volume := VolumeFromMountPoint(`C:\`)
	tree := NewSizeTree(volume, []TreeIndexEntry{
		{Name: volume.Label, IsDir: true, Used: true},
		{Parent: 0, Name: "Program Files", IsDir: true, Used: true},
		{Parent: 1, Name: "Vendor", IsDir: true, Used: true},
		{Parent: 2, Name: "app.dll", Size: 10000, Used: true},
		{Parent: 0, Name: "Users", IsDir: true, Used: true},
		{Parent: 4, Name: "movie.mp4", Size: 100, Used: true},
	})
	got := tree.LargestFiles(2)
	if len(got) != 1 || got[0].Name != "movie.mp4" {
		t.Fatalf("largest files=%+v, want user movie only", got)
	}
}

func TestSizeTreeStructAlignmentAndHeapCSR(t *testing.T) {
	if got := unsafe.Sizeof(TreeIndexEntry{}); got > 40 {
		t.Fatalf("TreeIndexEntry size = %d bytes, want <= 40", got)
	}
	if got := unsafe.Sizeof(treeSlot{}); got > 48 {
		t.Fatalf("treeSlot size = %d bytes, want <= 48", got)
	}

	root := t.TempDir()
	tree := fixtureSizeTree(root)
	if len(tree.childStart) != len(tree.entries)+1 || len(tree.childEdits) != 0 {
		t.Fatalf("expected compact CSR after build: start=%d entries=%d edits=%d", len(tree.childStart), len(tree.entries), len(tree.childEdits))
	}
	if got := len(tree.childAt); got != 8 {
		t.Fatalf("CSR edge count = %d, want 8", got)
	}

	// Clone shares read-only CSR until an incremental edit occurs, and isolates
	// writes between original, clone, and sibling clones.
	cloneA := tree.Clone()
	cloneB := tree.Clone()
	if !cloneA.UpsertFileWithMtime(filepath.Join(root, "proj", "addedA.txt"), 123, 77) {
		t.Fatal("cloneA upsert failed")
	}
	if _, ok := tree.FindNodeByPath(filepath.Join(root, "proj", "addedA.txt")); ok {
		t.Fatal("cloneA upsert mutated original CSR")
	}
	if _, ok := cloneB.FindNodeByPath(filepath.Join(root, "proj", "addedA.txt")); ok {
		t.Fatal("cloneA upsert leaked into sibling clone")
	}
	if !cloneB.UpsertFileWithMtime(filepath.Join(root, "proj", "addedB.txt"), 456, 88) {
		t.Fatal("cloneB upsert failed")
	}
	if _, ok := cloneA.FindNodeByPath(filepath.Join(root, "proj", "addedB.txt")); ok {
		t.Fatal("cloneB upsert leaked into cloneA")
	}

	// AppendSubtree + RemoveSubtreeInplace + RebuildChildArrays compact edits back into CSR.
	sub := NewSizeTree(VolumeFromMountPoint(filepath.Join(root, "extra")), []TreeIndexEntry{
		{Parent: 0, Name: "extra", IsDir: true, Used: true},
		{Parent: 0, Name: "leaf.bin", Size: 50, Used: true, Mtime: 9},
	})
	cloneA.AppendSubtree(0, sub, "extra")
	if _, ok := cloneA.FindNodeByPath(filepath.Join(root, "extra", "leaf.bin")); !ok {
		t.Fatal("appended subtree leaf missing")
	}
	cloneA.RemoveSubtreeInplace(7) // remove "other" (e.txt=500)
	cloneA.RebuildChildArrays()
	if len(cloneA.childEdits) != 0 {
		t.Fatalf("RebuildChildArrays left %d edits", len(cloneA.childEdits))
	}
	wantSize := uint64(1500 + 123 + 50 - 500)
	if cloneA.SizeOf(0) != wantSize {
		t.Fatalf("cloneA root size = %d, want %d", cloneA.SizeOf(0), wantSize)
	}
	compacted := NewSizeTree(cloneA.Volume(), cloneA.CompactEntries())
	if compacted.SizeOf(0) != wantSize || compacted.FileCountOf(0) != cloneA.FileCountOf(0) {
		t.Fatalf("compact roundtrip mismatch: size=%d/%d files=%d/%d", compacted.SizeOf(0), wantSize, compacted.FileCountOf(0), cloneA.FileCountOf(0))
	}
}

func TestSizeTreeChildNamesCacheBounded(t *testing.T) {
	root := t.TempDir()
	const dirs = maxCachedChildNameDirs + 256
	entries := make([]TreeIndexEntry, 0, 1+dirs*2)
	entries = append(entries, TreeIndexEntry{Parent: 0, Name: root, IsDir: true, Used: true})
	for i := 0; i < dirs; i++ {
		dirIdx := uint32(len(entries))
		entries = append(entries,
			TreeIndexEntry{Parent: 0, Name: fmt.Sprintf("d%05d", i), IsDir: true, Used: true},
			TreeIndexEntry{Parent: dirIdx, Name: "f.txt", Size: 1, Used: true},
		)
	}
	tree := NewSizeTree(VolumeFromMountPoint(root), entries)
	for i := 0; i < dirs; i++ {
		p := filepath.Join(root, fmt.Sprintf("d%05d", i), "f.txt")
		if _, ok := tree.FindNodeByPath(p); !ok {
			t.Fatalf("missing %s", p)
		}
		if len(tree.childNames) > maxCachedChildNameDirs {
			t.Fatalf("childNames exceeded cap: %d > %d", len(tree.childNames), maxCachedChildNameDirs)
		}
	}
	if tree.childNameCount < 0 {
		t.Fatalf("negative childNameCount: %d", tree.childNameCount)
	}
	tree.RemoveSubtreeInplace(1)
	if tree.childNameCount < 0 {
		t.Fatalf("negative childNameCount after removal: %d", tree.childNameCount)
	}
}

func TestSizeTreeZeroCopyMatchersEquivalence(t *testing.T) {
	patterns := []string{
		"", "txt", "B.TXT", "*.txt", "*cache*log*", "file?.bin", "文档?测试*",
		strings.Repeat("a?", 40) + "*", // > 64 runes fallback path
	}
	names := []string{
		"", "a.txt", "B.txt", "my-CACHE-01.LOG", "file1.bin", "file12.bin",
		"文档A测试.dat", "文档字测试.dat", "文档ab测试.dat", strings.Repeat("ax", 40) + "tail",
	}
	for _, pat := range patterns {
		p := ParseNamePattern(pat)
		for _, name := range names {
			want := p.MatchesRaw(name)
			got := patternMatchesBytes(p, []byte(name))
			if got != want {
				t.Fatalf("patternMatchesBytes(%q, %q) = %v, want %v", pat, name, got, want)
			}
		}
	}
	subPat := ParseNamePattern("CACHE")
	wildPat := ParseNamePattern("*cache*log*")
	sampleBytes := []byte("my-CACHE-01.LOG")
	if allocs := testing.AllocsPerRun(20, func() {
		if !patternMatchesBytes(subPat, sampleBytes) || !patternMatchesBytes(wildPat, sampleBytes) {
			t.Fatal("expected match")
		}
	}); allocs > 0 {
		t.Fatalf("patternMatchesBytes allocated %.0f times", allocs)
	}

	ntfsCases := []string{
		"", "$MFT", "$mftmirr", "DumpStack.log", "dumpstack.log.tmp", "$LogFile",
		"$Volume", "$AttrDef", "$Bitmap", "$Boot", "$BadClus", "$Secure", "$UpCase",
		"$Extend", "pagefile.sys", "HIBERFIL.SYS", "SwapFile.sys",
		"System Volume Information", "dumpstack.lo", "notes.txt", "$other",
	}
	for _, name := range ntfsCases {
		if got, want := isNTFSMetaNameBytes([]byte(name)), IsNTFSMetaName(name); got != want {
			t.Fatalf("isNTFSMetaNameBytes(%q) = %v, want %v", name, got, want)
		}
	}
	if allocs := testing.AllocsPerRun(20, func() {
		for _, name := range ntfsCases {
			_ = isNTFSMetaNameBytes([]byte(name))
		}
	}); allocs > 0 {
		t.Fatalf("isNTFSMetaNameBytes allocated %.0f times", allocs)
	}

	declutterCases := []string{
		"", ".git", ".hidden", "node_modules", "NODE_MODULES", "Library", "AppData",
		"Application Data", "Application Support", "Local Settings", "target", "dist",
		"build", "out", "bin", "obj", "pkg", "vendor", "pods", "DerivedData",
		"bower_components", "venv", "env", "__pycache__", "cache", "caches", "temp",
		"tmp", "logs", "gems", "site-packages", "docs", "doc", "documentation",
		"manual", "sdk", "javadoc", "$RECYCLE.BIN", "System Volume Information",
		"src", "photos", "项目", "sd\u212a", // Kelvin sign folds to 'k' under Unicode ToLower
	}
	for _, name := range declutterCases {
		if got, want := isDeclutterIgnoredDirNameBytes([]byte(name)), IsDeclutterIgnoredDirName(name); got != want {
			t.Fatalf("isDeclutterIgnoredDirNameBytes(%q) = %v, want %v", name, got, want)
		}
	}
	asciiDir := []byte("NODE_MODULES")
	if allocs := testing.AllocsPerRun(20, func() {
		if !isDeclutterIgnoredDirNameBytes(asciiDir) {
			t.Fatal("expected ignored")
		}
	}); allocs > 0 {
		t.Fatalf("isDeclutterIgnoredDirNameBytes allocated %.0f times", allocs)
	}
}

func TestSizeTreeHotpathZeroAllocsAndSearchEquivalence(t *testing.T) {
	root := t.TempDir()
	const count = 6000
	entries := make([]TreeIndexEntry, 0, count+5)
	entries = append(entries,
		TreeIndexEntry{Parent: 0, Name: root, IsDir: true, Used: true},
		TreeIndexEntry{Parent: 0, Name: "work", IsDir: true, Used: true},
		TreeIndexEntry{Parent: 0, Name: "hidden", IsDir: true, Used: true},
		TreeIndexEntry{Parent: 0, Name: "node_modules", IsDir: true, Used: true},
	)
	for i := 0; i < count; i++ {
		parent := uint32(1)
		name := fmt.Sprintf("item-%05d.dat", i)
		if i == count-5 {
			name = "needle-late.log"
		}
		if i == 10 {
			name = "needle-early.log"
		}
		entries = append(entries, TreeIndexEntry{Parent: parent, Name: name, Size: uint64(i + 1), Used: true, Mtime: uint64(i)})
	}
	entries = append(entries, TreeIndexEntry{Parent: 3, Name: "ignored.dat", Size: 999999, Used: true})
	tree := NewSizeTree(VolumeFromMountPoint(root), entries)

	hiddenDirs := map[uint32]bool{2: true}
	if allocs := testing.AllocsPerRun(10, func() {
		for i := uint32(0); i < 512; i++ {
			_ = tree.SizeOf(i)
			_ = tree.FileCountOf(i)
			_, _ = tree.ParentOf(i)
			_ = tree.underHiddenLargestDir(i, hiddenDirs)
		}
	}); allocs > 0 {
		t.Fatalf("SizeOf/FileCountOf/ParentOf/underHiddenLargestDir allocated %.0f times", allocs)
	}

	// Ancestor walk uses stack buffer, zero heap allocations.
	targetPath := filepath.Join(root, "work", "item-00001.dat")
	if _, ok := tree.FindNodeByPath(targetPath); !ok {
		t.Fatal("target missing")
	}
	var visitedSum uint64
	if allocs := testing.AllocsPerRun(10, func() {
		tree.ancestors(1, func(s *treeSlot) {
			visitedSum += s.Size
		})
	}); allocs > 0 || visitedSum == 0 {
		t.Fatalf("ancestors allocated %.0f times (visitedSum=%d)", allocs, visitedSum)
	}

	// CollectSubtreeFiles skips declutter-ignored directory and honors size range.
	collected := tree.CollectSubtreeFiles(0, 4, uint64(count-2), math.MaxUint64)
	if len(collected) != 3 {
		t.Fatalf("CollectSubtreeFiles returned %d files, want 3 (node_modules ignored)", len(collected))
	}

	// SearchCancellable preserves slot-order cap + size sort across > 4096 nodes.
	hits := tree.SearchCancellable(context.Background(), "needle*.log", 10)
	if len(hits) != 2 || hits[0].Name != "needle-late.log" || hits[1].Name != "needle-early.log" {
		t.Fatalf("unexpected search hits: %+v", hits)
	}
	capped := tree.SearchCancellable(context.Background(), "needle*.log", 1)
	if len(capped) != 1 || capped[0].Name != "needle-early.log" {
		t.Fatalf("capped search did not keep slot order: %+v", capped)
	}
	if empty := tree.SearchCancellable(context.Background(), "definitely-no-match", 10); len(empty) != 0 {
		t.Fatalf("expected no hits, got %+v", empty)
	}

	// Compare topNodes ordering against brute force.
	top := tree.topNodes(context.Background(), 5, true)
	if len(top) != 5 || top[0].size != 999999 {
		t.Fatalf("unexpected topNodes: %+v", top)
	}
	// Verify empty search returns root first.
	emptyHits := tree.SearchCancellable(context.Background(), "", 3)
	if len(emptyHits) != 3 || emptyHits[0].Path != root {
		t.Fatalf("unexpected empty search hits: %+v", emptyHits)
	}
	// Verify clone produces identical search hits.
	if !reflect.DeepEqual(tree.Clone().SearchCancellable(context.Background(), "needle*.log", 10), hits) {
		t.Fatal("clone search results diverged")
	}
}

func benchmarkHeapTree(b *testing.B, n int) *SizeTree {
	b.Helper()
	root := b.TempDir()
	entries := make([]TreeIndexEntry, 0, n+2)
	entries = append(entries,
		TreeIndexEntry{Parent: 0, Name: root, IsDir: true, Used: true},
		TreeIndexEntry{Parent: 0, Name: "work", IsDir: true, Used: true},
	)
	for i := 0; i < n; i++ {
		entries = append(entries, TreeIndexEntry{
			Parent: 1,
			Name:   fmt.Sprintf("file-%06d.bin", i),
			Size:   uint64((i*7919)%100000 + 1),
			Used:   true,
			Mtime:  uint64(i),
		})
	}
	return NewSizeTree(VolumeFromMountPoint(root), entries)
}

func BenchmarkSizeTreeTopNodes(b *testing.B) {
	tree := benchmarkHeapTree(b, 50_000)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := tree.topNodes(ctx, 50, true); len(got) != 50 {
			b.Fatal(len(got))
		}
	}
}

func BenchmarkSizeTreeSearchNonEmpty(b *testing.B) {
	tree := benchmarkHeapTree(b, 50_000)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := tree.SearchCancellable(ctx, "file-049999.bin", 20); len(got) != 1 {
			b.Fatal(len(got))
		}
	}
}

func BenchmarkSizeTreeRebuildChildArrays(b *testing.B) {
	tree := benchmarkHeapTree(b, 50_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tree.RebuildChildArrays()
	}
}

func BenchmarkSizeTreeClone(b *testing.B) {
	tree := benchmarkHeapTree(b, 50_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = tree.Clone()
	}
}

func TestUpsertFileWithMtimeSkipsNoOpAndMtimeOnlyAncestorOverrides(t *testing.T) {
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v := shortTestVolume('M')
	dirA := filepath.Join(v.Mount, "a")
	dirB := filepath.Join(dirA, "b")
	fileP := filepath.Join(dirB, "f.bin")
	baseTree := SizeTreeFromSnapshot(v, []TreeSnapshotEntry{
		{Path: v.Mount, IsDir: true},
		{Path: dirA, IsDir: true},
		{Path: dirB, IsDir: true},
		{Path: fileP, Size: 100, Mtime: 50},
	})
	if _, err := cache.Save(v, baseTree, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(v)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	tree := loaded.Scan.Tree.Clone()
	if tree.base == nil {
		t.Skip("mapped base unavailable on this platform")
	}

	// 1. Exact no-op update must not create any override.
	if !tree.UpsertFileWithMtime(fileP, 100, 50) {
		t.Fatal("no-op upsert returned false")
	}
	if len(tree.overrides) != 0 {
		t.Fatalf("no-op upsert created %d overrides, want 0", len(tree.overrides))
	}

	// 2. Mtime-only update must override only the file itself, not ancestors.
	if !tree.UpsertFileWithMtime(fileP, 100, 99) {
		t.Fatal("mtime-only upsert returned false")
	}
	fileIdx, ok := tree.FindNodeByPath(fileP)
	if !ok {
		t.Fatal("file missing after mtime-only upsert")
	}
	if len(tree.overrides) != 1 {
		t.Fatalf("mtime-only upsert created %d overrides, want 1 (file only)", len(tree.overrides))
	}
	if _, hasFile := tree.overrides[fileIdx]; !hasFile {
		t.Fatalf("expected override on file slot %d, got keys %v", fileIdx, tree.overrides)
	}
	if tree.slot(fileIdx).Mtime != 99 || tree.SizeOf(0) != 100 {
		t.Fatalf("unexpected mtime/size after mtime-only upsert: mtime=%d rootSize=%d", tree.slot(fileIdx).Mtime, tree.SizeOf(0))
	}

	// 3. Size change must still roll up to all ancestors.
	if !tree.UpsertFileWithMtime(fileP, 250, 99) {
		t.Fatal("size upsert returned false")
	}
	if tree.SizeOf(0) != 250 {
		t.Fatalf("root size = %d, want 250", tree.SizeOf(0))
	}
	dirBIdx, ok := tree.FindNodeByPath(dirB)
	if !ok || tree.SizeOf(dirBIdx) != 250 {
		t.Fatalf("dirB size = %d (ok=%v), want 250", tree.SizeOf(dirBIdx), ok)
	}
}

func TestFindNodeByPathFastPathMatchesUncleanAndUnixBackslash(t *testing.T) {
	v := VolumeFromMountPoint("/")
	if filepath.Separator != '/' {
		t.Skip("unix separator test")
	}
	tree := SizeTreeFromSnapshot(v, []TreeSnapshotEntry{
		{Path: "/", IsDir: true},
		{Path: "/dir", IsDir: true},
		{Path: "/dir/.hidden", IsDir: true},
		{Path: "/dir/.hidden/..dots", Size: 10},
		{Path: `/dir/back\slash.txt`, Size: 20},
	})
	for _, p := range []string{
		"/",
		"/dir",
		"/dir/",
		"/dir//.hidden/..dots",
		"/dir/.hidden/../.hidden/..dots",
		`/dir/back\slash.txt`,
	} {
		idx, ok := tree.FindNodeByPath(p)
		if !ok {
			t.Fatalf("FindNodeByPath(%q) failed", p)
		}
		chain := tree.FindPath(p)
		if len(chain) == 0 || chain[len(chain)-1] != idx {
			t.Fatalf("FindPath(%q) = %v, want tail %d", p, chain, idx)
		}
	}
	if _, ok := tree.FindNodeByPath("/dir/missing"); ok {
		t.Fatal("missing path unexpectedly found")
	}
}

func TestRelWithinWindowsDriveMountFastPath(t *testing.T) {
	for _, tc := range []struct {
		mount, path string
		wantRel     string
		wantOK      bool
		wantHandled bool
	}{
		{`C:\`, `C:\`, ".", true, true},
		{`C:\`, `c:\Users\Alice\a.txt`, `Users\Alice\a.txt`, true, true},
		{`C:\`, `D:\Users\Alice\a.txt`, "", false, true},
		{`C:\Work`, `c:\work`, ".", true, true},
		{`C:\Work`, `C:\Work\repo\file.go`, `repo\file.go`, true, true},
		{`C:\Work`, `C:\Worker\file.go`, "", false, true},
		{`C:\`, `C:\Users\.git\..dots`, `Users\.git\..dots`, true, true},
		{`C:\`, `C:\Users\..\Windows`, "", false, false},
		{`C:\`, `C:\Users\\a`, "", false, false},
		{`C:\`, `C:/Users/a`, "", false, false},
		{`\\server\share`, `\\server\share\a`, "", false, false},
	} {
		rel, ok, handled := relWithinWindowsDriveMount(tc.mount, tc.path)
		if rel != tc.wantRel || ok != tc.wantOK || handled != tc.wantHandled {
			t.Errorf("relWithinWindowsDriveMount(%q, %q) = (%q, %v, %v), want (%q, %v, %v)",
				tc.mount, tc.path, rel, ok, handled, tc.wantRel, tc.wantOK, tc.wantHandled)
		}
	}
}
