package diskindex

import (
	"context"
	"math"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// The spill belongs to this call until a successful result transfers it;
// callers never see a failed scan's spill, so they cannot remove it.
func finishMacWalkScan(ctx context.Context, raw platform.MacWalkResult, walkErr error, started time.Time) (ScanResult, error) {
	if walkErr != nil {
		raw.Spill.Remove()
		return ScanResult{}, walkErr
	}
	scan, err := BuildMacWalkScanResult(ctx, raw)
	if err != nil {
		raw.Spill.Remove()
		return ScanResult{}, err
	}
	scan.ElapsedMS = uint64(time.Since(started).Milliseconds())
	return scan, nil
}

// BuildMacWalkScanResult preserves allocated-byte measurements and incomplete
// coverage. Missing children below an unreadable/dataless root remain unknown.
func BuildMacWalkScanResult(ctx context.Context, raw platform.MacWalkResult) (ScanResult, error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	// The caller streams the spill into either a full base or a private
	// refresh candidate; do not first materialize another in-memory tree.
	if raw.Spill != nil {
		blocked := make([]string, len(raw.Incomplete))
		for i, gap := range raw.Incomplete {
			blocked[i] = gap.Path
		}
		return ScanResult{Volume: raw.Volume, ElapsedMS: 0, Spill: raw.Spill, SpillRoot: raw.Entries[0].Name, SpillBlocked: blocked}, nil
	}
	if raw.RootIndex != 0 || len(raw.Entries) == 0 || len(raw.Entries) > math.MaxUint32 || !raw.Entries[0].Used || !raw.Entries[0].IsDir {
		return ScanResult{}, platform.ErrMacWalkMalformed
	}
	entries := make([]TreeIndexEntry, len(raw.Entries))
	for i, entry := range raw.Entries {
		if i%4096 == 0 && ctx.Err() != nil {
			return ScanResult{}, ctx.Err()
		}
		if entry.Parent >= uint64(len(raw.Entries)) {
			return ScanResult{}, platform.ErrMacWalkMalformed
		}
		// Match the spill ABI: future mtimes saturate instead of wrapping.
		entries[i] = TreeIndexEntry{Parent: uint32(entry.Parent), Name: entry.Name, IsDir: entry.IsDir, Size: entry.Size, Used: entry.Used, Mtime: min(entry.Mtime, uint64(math.MaxUint32))}
	}
	result := ScanResult{Volume: raw.Volume, Tree: NewSizeTree(raw.Volume, entries)}
	for _, incomplete := range raw.Incomplete {
		result.Tree.blocked = append(result.Tree.blocked, incomplete.Path)
	}
	refreshDiskScanTotals(&result)
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	return result, nil
}
