package core

import (
	"context"

	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func NewWindowsDiskIndex(ctx context.Context) (*DiskIndex, error) {
	return diskindex.NewWindowsDiskIndex(ctx)
}

func NewWindowsDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache) *DiskIndex {
	return diskindex.NewWindowsDiskIndexWithCache(ctx, cache)
}

func ScanVolume(ctx context.Context, volume VolumeID, topN int) (ScanResult, error) {
	return diskindex.ScanVolume(ctx, volume, topN)
}
