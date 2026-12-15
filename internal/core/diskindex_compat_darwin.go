package core

import (
	"context"

	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func NewMacDiskIndex(ctx context.Context) (*DiskIndex, error) {
	return diskindex.NewMacDiskIndex(ctx)
}

func NewMacDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache) *DiskIndex {
	return diskindex.NewMacDiskIndexWithCache(ctx, cache)
}

func ScanVolume(ctx context.Context, volume VolumeID, topN int) (ScanResult, error) {
	return diskindex.ScanVolume(ctx, volume, topN)
}
