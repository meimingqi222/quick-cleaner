package diskindex

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func TestMFTDomainAdapter(t *testing.T) {
	root := t.TempDir()
	raw := platform.MFTScanResult{Volume: VolumeFromMountPoint(root), RootRecord: 5, Entries: make([]platform.MFTEntry, 24), RecordsExpected: 24, MFTRunBytes: 4096, ExtRecords: 2}
	raw.Entries[0] = platform.MFTEntry{Parent: 5, Name: "$MFT", Used: true, Size: 40}
	raw.Entries[5] = platform.MFTEntry{Parent: 5, Name: ".", Used: true, IsDir: true}
	raw.Entries[6] = platform.MFTEntry{Parent: 5, Name: "first", Used: true, IsDir: true}
	raw.Entries[7] = platform.MFTEntry{Parent: 5, Name: "second", Used: true, IsDir: true}
	raw.Entries[8] = platform.MFTEntry{Parent: 6, Name: "large.dat", Used: true, Size: 100, Mtime: 1234, LinkParents: []uint64{6, 7}}
	raw.Entries[9] = platform.MFTEntry{BaseRecord: 8, Size: 23, LinkParents: []uint64{7, 6}}
	raw.Entries[10] = platform.MFTEntry{BaseRecord: 8, LinkParents: []uint64{7}}
	raw.Entries[11] = platform.MFTEntry{Parent: 7, Name: "small.dat", Used: true, Size: 7}
	raw.Entries[12] = platform.MFTEntry{Parent: 7, Name: "unused.dat", Size: 999}
	raw.Entries[16] = platform.MFTEntry{Parent: 5, Name: "$user", Used: true, IsDir: true}
	raw.Entries[17] = platform.MFTEntry{Parent: 16, Name: "personal.txt", Used: true, Size: 3}
	raw.Entries[18] = platform.MFTEntry{BaseRecord: 7, Size: 500}
	raw.Entries[19] = platform.MFTEntry{Parent: 999, Name: "orphan.dat", Used: true, Size: 5}
	got, err := BuildMFTScanResult(context.Background(), raw, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.UniqueSize != 178 || got.TotalSize != 301 || got.UniqueFiles != 5 || got.FileCount != 6 || got.DirCount != 4 || got.HardLinks != 1 || got.ExtDataMerged != 1 {
		t.Fatalf("extension/hard-link accounting: %+v", got)
	}
	if got.RecordsRead != 24 || got.RecordsExpected != 24 || got.MFTRunBytes != 4096 || got.ExtRecords != 2 {
		t.Fatalf("acquisition diagnostics lost: %+v", got)
	}
	tree := got.Tree
	if tree.Root() != 0 || tree.PathOf(0) != root || tree.PathOf(5) != filepath.Join(root, "$MFT") || tree.SizeOf(0) != 296 || tree.FileCountOf(0) != 5 || tree.SizeOf(6) != 123 || tree.SizeOf(7) != 130 {
		t.Fatalf("root remapping and ancestor aggregation: %+v", tree.Children(0))
	}
	children := tree.Children(0)
	if len(children) != 3 || children[0].Name != "second" || children[1].Name != "first" || children[2].Name != "$user" {
		t.Fatalf("metadata is hidden, ordinary $ names remain visible: %v", children)
	}
	if len(tree.Children(7)) != 1 || tree.Children(7)[0].Name != "small.dat" {
		t.Fatal("must not invent an alias filename from an extra hard-link parent")
	}
	if len(got.Dirs) != 2 || got.Dirs[0].Size != 296 || got.Dirs[1].Path != filepath.Join(root, "second") || got.Dirs[1].Size != 130 {
		t.Fatalf("directory ranking: %v", got.Dirs)
	}
	for _, tree := range []*SizeTree{tree, tree.Clone()} {
		if len(tree.Search("$MFT", 10)) != 0 || len(tree.Children(0)) != 3 || tree.LargestFiles(1)[0].Size != 123 {
			t.Fatal("native metadata presentation policy lost")
		}
		for _, hit := range tree.Search("", 30) {
			if hit.Name == "$MFT" || hit.Name == "." {
				t.Fatalf("metadata appears in empty search: %+v", hit)
			}
		}
	}
	if raw.Entries[8].Size != 100 || len(raw.Entries[9].LinkParents) != 2 {
		t.Fatal("adapter mutated acquisition input")
	}
	// A regular directory-walk tree must not inherit NTFS-only presentation.
	plain := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{{IsDir: true, Used: true}, {Parent: 0, Name: "$MFT", Size: 2, Used: true}})
	if len(plain.Children(0)) != 1 || len(plain.Search("$MFT", 1)) != 1 {
		t.Fatal("metadata filtering leaked into non-NTFS trees")
	}
}

func TestMFTDomainRefusesInvalidRootAndCancellation(t *testing.T) {
	raw := platform.MFTScanResult{RootRecord: 5, Entries: make([]platform.MFTEntry, 6)}
	if _, err := BuildMFTScanResult(context.Background(), raw, 0); !errors.Is(err, platform.ErrMFTCorrupt) {
		t.Fatal(err)
	}
	raw.Entries[5] = platform.MFTEntry{Used: true, IsDir: true}
	raw.RootRecord = 0
	if _, err := BuildMFTScanResult(context.Background(), raw, 0); !errors.Is(err, platform.ErrMFTCorrupt) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := BuildMFTScanResult(ctx, raw, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBuildMFTPersistenceSafetyOrphansAndFutureMtime(t *testing.T) {
	// Use a short synthetic volume mount rather than t.TempDir() so the
	// hex-encoded cache + coverage filename never approaches the 255-byte
	// NTFS component limit regardless of the host TEMP path length.
	vol := shortTestVolume('Z')
	root := vol.Mount
	cacheDir := t.TempDir()

	raw := platform.MFTScanResult{
		Volume:          vol,
		RootRecord:      platform.MFTRootRecord,
		Entries:         make([]platform.MFTEntry, 32),
		RecordsExpected: 32,
		MFTRunBytes:     32 * 1024,
	}
	raw.Entries[0] = platform.MFTEntry{Parent: 5, Name: "$MFT", Used: true, Size: 1024, Mtime: 1700000000}
	raw.Entries[5] = platform.MFTEntry{Parent: 5, Name: ".", Used: true, IsDir: true, Mtime: 1700000000}
	raw.Entries[6] = platform.MFTEntry{Parent: 5, Name: "docs", Used: true, IsDir: true, Mtime: 1700000100}
	raw.Entries[7] = platform.MFTEntry{Parent: 5, Name: "links", Used: true, IsDir: true, Mtime: 1700000100}
	// Normal file with future timestamp (> uint32 max) and single parent (LinkParents == nil).
	raw.Entries[8] = platform.MFTEntry{
		Parent: 6, Name: "future.bin", Used: true, Size: 2048,
		Mtime: uint64(math.MaxUint32) + 86400,
	}
	// Hard-linked file with extension record contributing extra size + link parent.
	raw.Entries[9] = platform.MFTEntry{
		Parent: 6, Name: "shared.bin", Used: true, Size: 500, Mtime: 1700000200,
		LinkParents: []uint64{6, 7},
	}
	raw.Entries[10] = platform.MFTEntry{
		Parent: 999999, BaseRecord: 9, Size: 300, Mtime: uint64(math.MaxUint32) + 999,
		LinkParents: []uint64{7},
	}
	// Unused record carrying out-of-range parent + future mtime + bad name.
	raw.Entries[11] = platform.MFTEntry{
		Parent: 999999, Name: "bad/unused", Size: 9999, Used: false,
		Mtime: uint64(math.MaxUint32) + 5000,
	}
	// Used orphan whose parent exceeds len(Entries) / cacheParentMask.
	raw.Entries[12] = platform.MFTEntry{
		Parent: uint64(cacheParentMask) + 100, Name: "orphan-oob.dat", Used: true, Size: 777,
	}
	// Used orphan directory pointing to an unused slot, plus its child.
	raw.Entries[13] = platform.MFTEntry{Parent: 11, Name: "orphan-dir", Used: true, IsDir: true}
	raw.Entries[14] = platform.MFTEntry{Parent: 13, Name: "orphan-child.dat", Used: true, Size: 333}
	// Used cycle A <-> B disconnected from root.
	raw.Entries[15] = platform.MFTEntry{Parent: 16, Name: "cycle-a", Used: true, IsDir: true}
	raw.Entries[16] = platform.MFTEntry{Parent: 15, Name: "cycle-b", Used: true, IsDir: true}
	raw.Entries[17] = platform.MFTEntry{Parent: 16, Name: "cycle-leaf.dat", Used: true, Size: 111}
	// Used child whose parent is a regular file, not a directory.
	raw.Entries[18] = platform.MFTEntry{Parent: 8, Name: "under-file.dat", Used: true, Size: 222}

	got, err := BuildMFTScanResult(context.Background(), raw, 0)
	if err != nil {
		t.Fatalf("BuildMFTScanResult failed: %v", err)
	}

	// Must pass strict v7 validation directly without quarantine clone.
	if err := validateDiskTree(got.Tree, false); err != nil {
		t.Fatalf("validateDiskTree failed on MFT build: %v", err)
	}

	// Verify unused/orphan/cycle slots were cleared and never invented fake root paths.
	for _, idx := range []uint32{10, 11, 12, 13, 14, 15, 16, 17, 18} {
		slot := got.Tree.slot(idx)
		if slot.Used || slot.Parent != 0 || slot.Mtime != 0 {
			t.Fatalf("slot %d not cleanly cleared: %+v", idx, slot)
		}
	}
	for _, child := range got.Tree.Children(0) {
		if child.Name != "docs" && child.Name != "links" {
			t.Fatalf("unexpected root child (invented fake path?): %+v", child)
		}
	}

	// Future mtime must be clamped to math.MaxUint32; normal mtime preserved.
	if mtime := got.Tree.slot(8).Mtime; mtime != math.MaxUint32 {
		t.Fatalf("future mtime = %d, want %d", mtime, uint64(math.MaxUint32))
	}
	if mtime := got.Tree.slot(9).Mtime; mtime != 1700000200 {
		t.Fatalf("normal mtime = %d, want 1700000200", mtime)
	}

	// Hardlink accounting on reachable file with extension data.
	if got.Tree.SizeOf(6) != 2048+800 || got.Tree.SizeOf(7) != 800 {
		t.Fatalf("dir sizes = (docs=%d, links=%d), want (2848, 800)", got.Tree.SizeOf(6), got.Tree.SizeOf(7))
	}

	// Real cache Save + Load must succeed without ErrDiskIndexCorrupt.
	cache, err := NewDiskIndexCache(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Save(vol, got.Tree, 42); err != nil {
		t.Fatalf("cache.Save failed: %v", err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatalf("cache.Load failed: %v", err)
	}
	idx, ok := loaded.Scan.Tree.FindNodeByPath(filepath.Join(root, "docs", "future.bin"))
	if !ok {
		t.Fatal("reloaded tree missing docs/future.bin")
	}
	if loaded.Scan.Tree.SizeOf(idx) != 2048 || loaded.Scan.Tree.slot(idx).Mtime != math.MaxUint32 {
		t.Fatalf("reloaded future.bin mismatch: size=%d mtime=%d", loaded.Scan.Tree.SizeOf(idx), loaded.Scan.Tree.slot(idx).Mtime)
	}
}

// P2-3: Compaction during v7 cache Save renumbers slots below 16. Ordinary
// $-prefixed directories such as "$user" must remain visible after reload,
// while true NTFS reserved metadata names ("$MFT", ".") stay hidden.
func TestMFTCompactedDollarUserDirRemainsVisible(t *testing.T) {
	vol := shortTestVolume('Y')
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw := platform.MFTScanResult{
		Volume:          vol,
		RootRecord:      platform.MFTRootRecord,
		Entries:         make([]platform.MFTEntry, 24),
		RecordsExpected: 24,
	}
	raw.Entries[0] = platform.MFTEntry{Parent: 5, Name: "$MFT", Used: true, Size: 40}
	raw.Entries[5] = platform.MFTEntry{Parent: 5, Name: ".", Used: true, IsDir: true}
	raw.Entries[16] = platform.MFTEntry{Parent: 5, Name: "$user", Used: true, IsDir: true}
	raw.Entries[17] = platform.MFTEntry{Parent: 16, Name: "notes.txt", Used: true, Size: 99}

	got, err := BuildMFTScanResult(context.Background(), raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Save(vol, got.Tree, 7); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	tree := loaded.Scan.Tree
	idx, ok := tree.FindNodeByPath(filepath.Join(vol.Mount, "$user"))
	if !ok || idx >= 16 {
		t.Fatalf("expected compacted $user at slot < 16, got idx=%d ok=%v", idx, ok)
	}
	children := tree.Children(0)
	if len(children) != 1 || children[0].Name != "$user" {
		t.Fatalf("Children(0) = %+v, want [$user] visible and $MFT hidden", children)
	}
	if hits := tree.Search("$user", 10); len(hits) != 1 || hits[0].Name != "$user" {
		t.Fatalf("Search($user) = %+v, want 1 hit", hits)
	}
	if hits := tree.Search("$MFT", 10); len(hits) != 0 {
		t.Fatalf("Search($MFT) = %+v, want 0 hits", hits)
	}
}

// Hard-linked NTFS file statistics (UniqueSize, UniqueFiles, TotalSize,
// FileCount) must remain identical across MFT full scan, v7 cache reload
// (including mapped rebind), incremental delta reload, and prune.
func TestMFTHardLinkStatsStableAcrossCacheReloadAndDelta(t *testing.T) {
	vol := shortTestVolume('Q')
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw := platform.MFTScanResult{
		Volume:          vol,
		RootRecord:      platform.MFTRootRecord,
		Entries:         make([]platform.MFTEntry, 16),
		RecordsExpected: 16,
	}
	raw.Entries[5] = platform.MFTEntry{Parent: 5, Name: ".", Used: true, IsDir: true}
	raw.Entries[6] = platform.MFTEntry{Parent: 5, Name: "dirA", Used: true, IsDir: true}
	raw.Entries[7] = platform.MFTEntry{Parent: 5, Name: "dirB", Used: true, IsDir: true}
	raw.Entries[8] = platform.MFTEntry{
		Parent: 6, Name: "shared.bin", Used: true, Size: 100,
		LinkParents: []uint64{6, 7},
	}

	full, err := BuildMFTScanResult(context.Background(), raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertStats := func(stage string, s ScanResult, wantTotal, wantUnique, wantFiles, wantUniqueFiles uint64) {
		t.Helper()
		if s.TotalSize != wantTotal || s.UniqueSize != wantUnique || s.FileCount != wantFiles || s.UniqueFiles != wantUniqueFiles {
			t.Fatalf("%s stats = (TotalSize=%d UniqueSize=%d FileCount=%d UniqueFiles=%d), want (%d %d %d %d)",
				stage, s.TotalSize, s.UniqueSize, s.FileCount, s.UniqueFiles,
				wantTotal, wantUnique, wantFiles, wantUniqueFiles)
		}
	}
	assertStats("full-mft", full, 200, 100, 2, 1)

	if _, err := cache.Save(vol, full.Tree, 10); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	assertStats("cache-reload", loaded.Scan, 200, 100, 2, 1)

	// Incremental edit + delta reload on mapped base must preserve hard-link delta.
	edited := loaded.Scan
	edited.Tree = loaded.Scan.Tree.Clone()
	extraPath := filepath.Join(vol.Mount, "dirA", "extra.bin")
	edited.Tree.UpsertFileWithMtime(extraPath, 50, 1234)
	edited.Tree.RebuildChildArrays()
	refreshDiskScanTotals(&edited)
	assertStats("incremental-refresh", edited, 250, 150, 3, 2)

	if _, err := cache.PersistIncremental(vol, edited.Tree, 20); err != nil {
		t.Fatal(err)
	}
	reloadedDelta, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedDelta.Scan.Tree.base != nil {
		t.Cleanup(reloadedDelta.Scan.Tree.base.mapped.close)
	}
	if !reloadedDelta.DeltaApplied {
		t.Fatal("expected delta to apply on reload")
	}
	assertStats("delta-reload", reloadedDelta.Scan, 250, 150, 3, 2)

	// Pruning the ordinary file restores the original hard-linked totals.
	pruned := reloadedDelta.Scan
	pruned.Tree = reloadedDelta.Scan.Tree.Clone()
	idx, ok := pruned.Tree.FindNodeByPath(extraPath)
	if !ok {
		t.Fatal("extra.bin missing before prune")
	}
	pruned.Tree.RemoveSubtreeInplace(idx)
	refreshDiskScanTotals(&pruned)
	assertStats("after-prune", pruned, 200, 100, 2, 1)
}

func TestDiskIndexPruneOnlyOneMFTLink(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	vol := VolumeFromMountPoint(root)
	writeTestFile(t, filepath.Join(root, "b", "survivor.bin"), 100)
	raw := platform.MFTScanResult{Volume: vol, RootRecord: 5, Entries: make([]platform.MFTEntry, 10)}
	raw.Entries[5] = platform.MFTEntry{Used: true, IsDir: true, Name: "."}
	raw.Entries[6] = platform.MFTEntry{Used: true, IsDir: true, Name: "a", Parent: 5}
	raw.Entries[7] = platform.MFTEntry{Used: true, IsDir: true, Name: "b", Parent: 5}
	raw.Entries[8] = platform.MFTEntry{Used: true, Name: "primary.bin", Parent: 6, Size: 100, LinkParents: []uint64{7}}
	raw.Entries[9] = platform.MFTEntry{Used: true, Name: "ordinary.bin", Parent: 7, Size: 10}
	scan, err := BuildMFTScanResult(ctx, raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.SaveWatermark(vol, scan.Tree, IndexWatermark{Position: 1, Identity: 2}); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(vol)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scan.Tree.base != nil {
		t.Cleanup(loaded.Scan.Tree.base.mapped.close)
	}
	for _, snapshot := range []struct {
		name string
		scan *ScanResult
	}{{"heap", &scan}, {"cache", &loaded.Scan}} {
		t.Run(snapshot.name, func(t *testing.T) {
			alias := filepath.Join(vol.Mount, "b", "unnavigable-alias.bin")
			if display, needsRebuild := snapshot.scan.PruneGonePaths([]string{alias}, PruneProofUnknown); !needsRebuild || !display.Stale || display.UniqueSize != 110 {
				t.Fatalf("removing an unlisted alias did not invalidate the snapshot: %+v", display)
			}
			source := newMultiVolumeTestSource()
			source.set(vol.Mount, &testVolumeSourceState{currentErr: ErrJournalUnavailable})
			owner := NewDiskIndexWithCache(ctx, cache, source)
			t.Cleanup(owner.Close)
			if err := owner.Remember(ctx, snapshot.scan); err != nil {
				t.Fatal(err)
			}
			v := owner.lookupVolumeEntry(vol)
			v.watermark, v.hasWatermark = IndexWatermark{Position: 1, Identity: 2}, true
			gone := filepath.Join(vol.Mount, "a", "primary.bin")
			got, changed, err := owner.PrunePaths(ctx, vol, []string{gone}, PruneProofUnknown)
			if err != nil || !changed || got == nil {
				t.Fatalf("prune changed=%v err=%v", changed, err)
			}
			if _, found := got.Tree.FindNodeByPath(gone); found {
				t.Fatal("removed path remains visible")
			}
			if got.UniqueSize != 110 || !got.Stale {
				t.Fatalf("last known unique size/stale = %d/%v, want 110/true", got.UniqueSize, got.Stale)
			}
			// A display-only prune cannot advance or write a misleading checkpoint.
			if v.hasWatermark {
				t.Fatal("hard-link prune left a replayable watermark")
			}
			if _, err := cache.SaveWatermark(vol, got.Tree, v.watermark); !errors.Is(err, ErrDiskIndexIncomplete) {
				t.Fatalf("display-only tree was accepted for persistence: %v", err)
			}
			again, _, err := owner.PrunePaths(ctx, vol, []string{filepath.Join(vol.Mount, "b", "ordinary.bin")}, PruneProofUnknown)
			if err != nil || !again.Stale || again.UniqueSize != 110 {
				t.Fatalf("second prune lost last measured totals: %+v, %v", again, err)
			}
			if advanced, err := owner.Advance(ctx); advanced || err != nil {
				t.Fatalf("background attempted replay from an invalidated snapshot: %v, %v", advanced, err)
			}
			fresh, err := owner.Load(ctx, vol)
			if err != nil || fresh.Stale || fresh.FileCount != 1 {
				t.Fatalf("explicit refresh did not acquire the surviving link: %+v, %v", fresh, err)
			}
			if _, ok := fresh.Tree.FindNodeByPath(filepath.Join(root, "b", "survivor.bin")); !ok {
				t.Fatal("explicit refresh did not recover the surviving path")
			}
		})
	}
}

// A v7-cached tree cannot know per-file hard-link associations. Volume-wide
// hard-link existence (true on every real NTFS volume via WinSxS) must not
// condemn every prune as uncertain: only positive deletion-time probe evidence
// justifies the stale marker.
func TestDiskIndexPruneProofGovernsV7Uncertainty(t *testing.T) {
	ctx := context.Background()
	root := diskCacheVolumeDir(t)
	vol := VolumeFromMountPoint(root)
	writeTestFile(t, filepath.Join(root, "b", "survivor.bin"), 100)
	build := func() *ScanResult {
		raw := platform.MFTScanResult{Volume: vol, RootRecord: 5, Entries: make([]platform.MFTEntry, 10)}
		raw.Entries[5] = platform.MFTEntry{Used: true, IsDir: true, Name: "."}
		raw.Entries[6] = platform.MFTEntry{Used: true, IsDir: true, Name: "a", Parent: 5}
		raw.Entries[7] = platform.MFTEntry{Used: true, IsDir: true, Name: "b", Parent: 5}
		raw.Entries[8] = platform.MFTEntry{Used: true, Name: "primary.bin", Parent: 6, Size: 100, LinkParents: []uint64{7}}
		raw.Entries[9] = platform.MFTEntry{Used: true, Name: "ordinary.bin", Parent: 7, Size: 10}
		scan, err := BuildMFTScanResult(ctx, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		cache, err := NewDiskIndexCache(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cache.SaveWatermark(vol, scan.Tree, IndexWatermark{Position: 1, Identity: 2}); err != nil {
			t.Fatal(err)
		}
		loaded, err := cache.Load(vol)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Scan.Tree.base != nil {
			t.Cleanup(loaded.Scan.Tree.base.mapped.close)
		}
		if len(loaded.Scan.Tree.extraParents) != 0 {
			t.Fatal("cached tree unexpectedly kept hard-link associations")
		}
		return &loaded.Scan
	}
	gone := filepath.Join(vol.Mount, "b", "ordinary.bin")
	for _, tc := range []struct {
		name      string
		proof     PruneProof
		wantStale bool
	}{
		{"exact-probe-clears-pessimism", PruneProofExact, false},
		{"multi-link-evidence-stays-honest", PruneProofMultiLink, true},
		{"unprobed-legacy-conservative", PruneProofUnknown, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := build()
			updated, _ := scan.PruneGonePaths([]string{gone}, tc.proof)
			if updated.Stale != tc.wantStale {
				t.Fatalf("stale = %v, want %v (proof=%d)", updated.Stale, tc.wantStale, tc.proof)
			}
			if _, found := updated.Tree.FindNodeByPath(gone); found {
				t.Fatal("pruned path remains visible")
			}
		})
	}
}
