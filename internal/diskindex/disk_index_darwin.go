package diskindex

import (
	"context"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type nativeMacDiskIndexSource struct{}

func (nativeMacDiskIndexSource) Current(VolumeID) (IndexWatermark, error) {
	id, err := platform.CurrentFSEventID()
	if err != nil {
		return IndexWatermark{}, err
	}
	return IndexWatermark{Position: id}, nil
}

func (nativeMacDiskIndexSource) Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error) {
	raw, err := platform.ReadFSEventChanges(ctx, mount, since.Position, cacheDir)
	if err != nil || raw == nil {
		return nil, err
	}
	return &IndexChanges{
		Paths:            raw.Paths,
		MustRescan:       raw.MustRescan,
		Watermark:        IndexWatermark{Position: raw.LastEventID, Identity: since.Identity},
		RequiresFullScan: raw.RequiresFullScan,
		FullScanReason:   raw.FullScanReason,
		RawEventCount:    raw.RawEventCount,
		Incomplete:       raw.Incomplete,
		RootRescanFlags:  raw.RootRescanFlags,
	}, nil
}

func (nativeMacDiskIndexSource) Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error) {
	started := time.Now()
	var raw platform.MacWalkResult
	var err error
	if few {
		raw, err = platform.WalkMacVolumeFewThreads(ctx, volume, nil)
	} else {
		raw, err = platform.WalkMacVolume(ctx, volume, nil)
	}
	return finishMacWalkScan(ctx, raw, err, started)
}

func (nativeMacDiskIndexSource) ScanSubtree(ctx context.Context, volume VolumeID, estimated uint64, totalRoots int) (ScanResult, error) {
	started := time.Now()
	workers := 2
	switch {
	case totalRoots <= 2 || estimated >= 8_000:
		workers = 8
	case totalRoots <= 4 || estimated >= 1_000:
		workers = 4
	}
	raw, err := platform.WalkMacVolumeSubtree(ctx, volume, workers, nil)
	return finishMacWalkScan(ctx, raw, err, started)
}

func (nativeMacDiskIndexSource) CanonicalPath(path string) string {
	return platform.CanonicalFSEventPath(path)
}

func (nativeMacDiskIndexSource) IgnoredPath(path, mount string) bool {
	return platform.DiskWalkIgnoredPath(path, mount)
}

func NewMacDiskIndex(ctx context.Context) (*DiskIndex, error) {
	cache, err := NewDiskIndexCache("")
	if err != nil {
		return nil, err
	}
	return NewMacDiskIndexWithCache(ctx, cache), nil
}

// NewMacDiskIndexWithCache runs the product owner against an explicit cache,
// including disposable cache snapshots used by the command-line profiler.
func NewMacDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache) *DiskIndex {
	return NewDiskIndexWithCache(ctx, cache, nativeMacDiskIndexSource{})
}

// ScanVolume is an explicit fresh analysis, not a cache read. Product scan,
// search and disk controllers share a DiskIndex for cached/replayed analysis.
func ScanVolume(ctx context.Context, volume VolumeID, _ int) (ScanResult, error) {
	return (nativeMacDiskIndexSource{}).Scan(ctx, volume, false)
}
