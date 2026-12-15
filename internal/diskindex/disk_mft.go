package diskindex

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// mftBuildTimes is the post-parse work on the Rust MFT log line.
// Tree includes directory ranking when topN > 0. Product scans pass 0.
type mftBuildTimes struct {
	Merge, Aggregate, Tree time.Duration
}

// BuildMFTScanResult adapts raw record numbers to the shared root-zero tree.
// Extra hard-link parents contribute directory totals, not invented filenames:
// MFT's selected FILE_NAME alone supplies a navigable/deletable path.
func BuildMFTScanResult(ctx context.Context, raw platform.MFTScanResult, topN int) (ScanResult, error) {
	return buildMFTScanResult(ctx, raw, topN, nil)
}

func buildMFTScanResult(ctx context.Context, raw platform.MFTScanResult, topN int, times *mftBuildTimes) (ScanResult, error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	root := raw.RootRecord
	if root != platform.MFTRootRecord || root >= uint64(len(raw.Entries)) || len(raw.Entries) > math.MaxUint32 || !raw.Entries[root].Used || !raw.Entries[root].IsDir {
		return ScanResult{}, platform.ErrMFTCorrupt
	}
	mapRecord := func(record uint64) uint32 {
		if record >= uint64(len(raw.Entries)) {
			return math.MaxUint32
		}
		if record == root {
			return 0
		}
		if record == 0 {
			return uint32(root)
		}
		return uint32(record)
	}
	result := ScanResult{
		Volume: raw.Volume, RecordsRead: uint64(len(raw.Entries)),
		RecordsExpected: raw.RecordsExpected, MFTRunBytes: raw.MFTRunBytes, ExtRecords: raw.ExtRecords,
	}
	sizes := make([]uint64, len(raw.Entries))
	for i, entry := range raw.Entries {
		sizes[i] = entry.Size
	}
	merging := time.Now()
	for i, entry := range raw.Entries {
		if i%4096 == 0 && ctx.Err() != nil {
			return ScanResult{}, ctx.Err()
		}
		if entry.BaseRecord == 0 || entry.Size == 0 || entry.BaseRecord >= uint64(len(raw.Entries)) {
			continue
		}
		base := raw.Entries[entry.BaseRecord]
		if base.Used && !base.IsDir && base.BaseRecord == 0 {
			sizes[entry.BaseRecord] = saturatingAdd(sizes[entry.BaseRecord], entry.Size)
			result.ExtDataMerged++
		}
	}
	merged := time.Since(merging)
	building := time.Now()
	entries := make([]treeSlot, len(raw.Entries))
	for i, entry := range raw.Entries {
		used := entry.Used && entry.BaseRecord == 0
		if !used {
			continue
		}
		if entry.IsDir {
			result.DirCount++
		} else {
			result.UniqueSize = saturatingAdd(result.UniqueSize, sizes[i])
			result.UniqueFiles++
		}
		mappedIdx := mapRecord(uint64(i))
		parent := uint32(0)
		if mappedIdx != 0 {
			parent = mapRecord(entry.Parent)
			if parent >= uint32(len(entries)) || parent > cacheParentMask {
				// Orphan outside the MFT range: never store an out-of-range
				// parent (> cacheParentMask) or invent a fake root path.
				continue
			}
		}
		mtime := entry.Mtime
		if mtime > math.MaxUint32 {
			mtime = math.MaxUint32
		}
		entries[mappedIdx].TreeIndexEntry = TreeIndexEntry{
			Parent: parent, Name: entry.Name, IsDir: entry.IsDir,
			Size: sizes[i], Used: true, Mtime: mtime,
		}
	}
	entries[0].Parent = 0
	pruneUnreachableMFTSlots(entries)
	tree := newSizeTreeFromSlots(raw.Volume, entries)
	tree.ntfs = true
	built := time.Since(building)
	result.Tree, result.TotalSize, result.FileCount = tree, result.UniqueSize, result.UniqueFiles
	aggregating := time.Now()
	var seen map[[2]uint64]struct{}
	for i, entry := range raw.Entries {
		if i%4096 == 0 && ctx.Err() != nil {
			return ScanResult{}, ctx.Err()
		}
		if len(entry.LinkParents) == 0 {
			continue
		}
		record := uint64(i)
		if entry.BaseRecord != 0 {
			record = entry.BaseRecord
		}
		if record >= uint64(len(raw.Entries)) {
			continue
		}
		base := raw.Entries[record]
		if !base.Used || base.IsDir || base.BaseRecord != 0 {
			continue
		}
		mappedRecord := mapRecord(record)
		for _, parent := range entry.LinkParents {
			if parent == base.Parent {
				continue
			}
			key := [2]uint64{record, parent}
			if seen == nil {
				seen = make(map[[2]uint64]struct{})
			}
			if _, found := seen[key]; found {
				continue
			}
			seen[key] = struct{}{}
			result.HardLinks++
			result.TotalSize = saturatingAdd(result.TotalSize, sizes[record])
			result.FileCount++
			mapped := mapRecord(parent)
			if mapped < uint32(len(entries)) && mapped <= cacheParentMask && entries[mapped].Used && entries[mapped].IsDir && entries[mappedRecord].Used {
				tree.NoteExtraParent(mappedRecord, mapped)
				tree.ancestors(mapped, func(slot *treeSlot) {
					slot.Size = saturatingAdd(slot.Size, sizes[record])
					slot.files++
				})
			}
		}
	}
	aggregated := time.Since(aggregating)
	ranking := time.Now()
	if topN > 0 {
		var ranked []uint32
		for i := 0; i < tree.nodeCount(); i++ {
			if tree.IsDir(uint32(i)) && tree.SizeOf(uint32(i)) > 0 {
				ranked = append(ranked, uint32(i))
			}
		}
		sort.Slice(ranked, func(i, j int) bool {
			if tree.SizeOf(ranked[i]) != tree.SizeOf(ranked[j]) {
				return tree.SizeOf(ranked[i]) > tree.SizeOf(ranked[j])
			}
			return ranked[i] < ranked[j]
		})
		cache := make(map[uint32]string)
		for _, idx := range ranked[:min(topN, len(ranked))] {
			result.Dirs = append(result.Dirs, DirUsage{tree.PathOfWith(idx, cache), tree.SizeOf(idx), tree.FileCountOf(idx)})
		}
	}
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	if times != nil {
		times.Merge = merged
		times.Aggregate = aggregated
		times.Tree = built + time.Since(ranking)
	}
	return result, nil
}

// pruneUnreachableMFTSlots clears live nodes whose parent chain cannot reach
// root (0) without cycles or non-directory ancestors so v7 persistence never
// rejects an NTFS snapshot for orphan or cyclic records.
func pruneUnreachableMFTSlots(entries []treeSlot) {
	if len(entries) <= 1 {
		return
	}
	// 0 = unvisited, 1 = visiting, 2 = reaches root, 3 = unreachable/invalid.
	state := make([]uint8, len(entries))
	state[0] = 2
	var chain []uint32
	for i := 1; i < len(entries); i++ {
		if !entries[i].Used || state[i] != 0 {
			continue
		}
		p := entries[i].Parent
		if int(p) < len(entries) && state[p] == 2 && entries[p].Used && entries[p].IsDir {
			state[i] = 2
			continue
		}
		chain = chain[:0]
		cur := uint32(i)
		ok := false
		for {
			state[cur] = 1
			chain = append(chain, cur)
			parent := entries[cur].Parent
			if parent == cur || int(parent) >= len(entries) || parent > cacheParentMask || !entries[parent].Used || !entries[parent].IsDir {
				break
			}
			switch state[parent] {
			case 2:
				ok = true
			case 0:
				cur = parent
				continue
			}
			break
		}
		if ok {
			for _, idx := range chain {
				state[idx] = 2
			}
		} else {
			for _, idx := range chain {
				state[idx] = 3
				entries[idx] = treeSlot{}
			}
		}
	}
}
