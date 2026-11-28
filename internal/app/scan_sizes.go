package app

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type cachedDiskOwner interface {
	Cached(context.Context, core.VolumeID) (*core.ScanResult, error)
}

type peekDiskOwner interface {
	Peek(core.VolumeID) *core.ScanResult
}

func sizeVolumeKey(mount string) string {
	cleaned := filepath.Clean(mount)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func sizeCandidateVolumes(volumes []core.VolumeID) []core.VolumeID {
	if len(volumes) > 0 {
		return volumes
	}
	return []core.VolumeID{core.VolumeFromMountPoint("/")}
}

// Captured owner/trees are worker inputs; no UI-owned maps are read here.
func withCachedSizes(ctx context.Context, owner diskOwner, trees []*core.SizeTree) context.Context {
	return core.WithSizeIndexes(ctx, collectCachedSizeTrees(ctx, owner, trees, platform.ListVolumes()))
}

func collectCachedSizeTrees(ctx context.Context, owner diskOwner, trees []*core.SizeTree, volumes []core.VolumeID) []*core.SizeTree {
	merged := append([]*core.SizeTree(nil), trees...)
	if cached, ok := owner.(cachedDiskOwner); ok {
		seen := make(map[string]bool, len(merged))
		for _, t := range merged {
			if t != nil {
				seen[sizeVolumeKey(t.Volume().MountPoint())] = true
			}
		}
		var extras []*core.SizeTree
		for _, v := range sizeCandidateVolumes(volumes) {
			key := sizeVolumeKey(v.MountPoint())
			if seen[key] {
				continue
			}
			seen[key] = true
			if scan, err := cached.Cached(ctx, v); err == nil && scan != nil && scan.Tree != nil {
				extras = append(extras, scan.Tree)
			}
		}
		if len(extras) > 0 {
			merged = append(extras, merged...)
		}
	}
	return merged
}

// Residual detection should not wait for a cold multi-million-entry index.
func withAvailableSizes(ctx context.Context, owner diskOwner, trees []*core.SizeTree) context.Context {
	return core.WithSizeIndexes(ctx, collectAvailableSizeTrees(owner, trees, platform.ListVolumes()))
}

func collectAvailableSizeTrees(owner diskOwner, trees []*core.SizeTree, volumes []core.VolumeID) []*core.SizeTree {
	merged := append([]*core.SizeTree(nil), trees...)
	if peek, ok := owner.(peekDiskOwner); ok {
		seen := make(map[string]bool, len(merged))
		for _, t := range merged {
			if t != nil {
				seen[sizeVolumeKey(t.Volume().MountPoint())] = true
			}
		}
		var extras []*core.SizeTree
		for _, v := range sizeCandidateVolumes(volumes) {
			key := sizeVolumeKey(v.MountPoint())
			if seen[key] {
				continue
			}
			seen[key] = true
			if scan := peek.Peek(v); scan != nil && scan.Tree != nil {
				extras = append(extras, scan.Tree)
			}
		}
		if len(extras) > 0 {
			merged = append(extras, merged...)
		}
	}
	return merged
}
