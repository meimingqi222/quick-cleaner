package main

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func newNativeOwner(ctx context.Context, cache *diskindex.DiskIndexCache) (indexOwner, error) {
	return diskindex.NewMacDiskIndexWithCache(ctx, cache), nil
}
