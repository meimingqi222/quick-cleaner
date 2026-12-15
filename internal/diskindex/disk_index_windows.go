//go:build windows

package diskindex

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type nativeWindowsDiskIndexSource struct{}

// NewWindowsDiskIndex creates the Windows disk index owner backed by the
// default disk index cache and native NTFS MFT + USN journal source.
func NewWindowsDiskIndex(ctx context.Context) (*DiskIndex, error) {
	cache, err := NewDiskIndexCache("")
	if err != nil {
		return nil, err
	}
	return NewWindowsDiskIndexWithCache(ctx, cache), nil
}

// NewWindowsDiskIndexWithCache creates the Windows disk index owner against an
// explicit cache.
func NewWindowsDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache) *DiskIndex {
	return NewDiskIndexWithCache(ctx, cache, nativeWindowsDiskIndexSource{})
}

func (nativeWindowsDiskIndexSource) Current(volume VolumeID) (IndexWatermark, error) {
	info, err := platform.QueryUSNJournal(volume)
	if err != nil {
		return IndexWatermark{}, mapWindowsSourceErr(err)
	}
	if info.NextUSN < 0 {
		return IndexWatermark{}, fmt.Errorf("%w: negative next USN %d", platform.ErrUSNMalformed, info.NextUSN)
	}
	return IndexWatermark{
		Position: uint64(info.NextUSN),
		Identity: info.JournalID,
	}, nil
}

func (nativeWindowsDiskIndexSource) Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error) {
	if since.Position > math.MaxInt64 {
		return &IndexChanges{
			Watermark:        since,
			RequiresFullScan: true,
			FullScanReason:   "WatermarkOverflow",
		}, nil
	}
	raw, err := platform.ReadUSNChanges(ctx, VolumeFromMountPoint(mount), since.Identity, int64(since.Position), cacheDir)
	if err != nil {
		return nil, mapWindowsSourceErr(err)
	}
	return adaptUSNChanges(raw), nil
}

func (nativeWindowsDiskIndexSource) Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error) {
	if !few {
		scan, err := ScanVolume(ctx, volume, 0)
		if err != nil {
			return ScanResult{}, mapWindowsSourceErr(err)
		}
		return scan, nil
	}
	started := time.Now()
	raw, err := platform.WalkWindowsSubtree(ctx, volume.Mount)
	if err != nil {
		// Propagate root walk errors (including os.ErrPermission) directly so
		// refreshDiskIndex retains unreadable subtrees as uncertain coverage (P102).
		return ScanResult{}, err
	}
	return buildWindowsSubtreeScanResult(ctx, volume, raw, started)
}

func (nativeWindowsDiskIndexSource) CanonicalPath(path string) string {
	return filepath.Clean(path)
}

func (nativeWindowsDiskIndexSource) IgnoredPath(path, mount string) bool {
	return windowsIgnoredIndexPath(path, mount)
}

func mapWindowsSourceErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrSourceUnavailable) || errors.Is(err, ErrJournalUnavailable) {
		return err
	}
	if errors.Is(err, platform.ErrUSNJournalInactive) {
		return fmt.Errorf("%w: %w", ErrJournalUnavailable, err)
	}
	if errors.Is(err, platform.ErrUSNUnavailable) ||
		errors.Is(err, platform.ErrMFTUnsupported) ||
		errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w: %w", ErrSourceUnavailable, err)
	}
	var errno windows.Errno
	if errors.As(err, &errno) {
		switch errno {
		case windows.ERROR_JOURNAL_NOT_ACTIVE,
			windows.ERROR_JOURNAL_DELETE_IN_PROGRESS:
			return fmt.Errorf("%w: %w", ErrJournalUnavailable, err)
		case windows.ERROR_ACCESS_DENIED,
			windows.ERROR_PRIVILEGE_NOT_HELD,
			windows.ERROR_INVALID_FUNCTION,
			windows.ERROR_NOT_SUPPORTED,
			windows.ERROR_UNRECOGNIZED_VOLUME,
			windows.ERROR_NOT_READY,
			windows.ERROR_DEV_NOT_EXIST,
			windows.ERROR_BAD_NET_NAME:
			return fmt.Errorf("%w: %w", ErrSourceUnavailable, err)
		}
	}
	return err
}

func adaptUSNChanges(u *platform.USNChanges) *IndexChanges {
	if u == nil {
		return nil
	}
	var pos uint64
	reqFull := u.RequiresFullScan
	reason := u.FullScanReason
	if u.NextUSN >= 0 {
		pos = uint64(u.NextUSN)
	} else {
		reqFull = true
		if reason == "" {
			reason = "InvalidUSN"
		}
	}
	return &IndexChanges{
		Paths:            u.Paths,
		MustRescan:       u.MustRescan,
		SecurityChanged:  u.SecurityChanged,
		HardLinkChanged:  u.HardLinkChanged,
		Watermark:        IndexWatermark{Position: pos, Identity: u.JournalID},
		RequiresFullScan: reqFull,
		FullScanReason:   reason,
		RawEventCount:    u.RawEventCount,
		Incomplete:       u.Incomplete,
	}
}

func buildWindowsSubtreeScanResult(ctx context.Context, volume VolumeID, raw platform.WindowsSubtreeResult, started time.Time) (ScanResult, error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	if len(raw.Entries) == 0 || len(raw.Entries) > math.MaxUint32 {
		return ScanResult{}, ErrDiskIndexCorrupt
	}
	entries := make([]TreeIndexEntry, len(raw.Entries))
	for i, entry := range raw.Entries {
		if i%4096 == 0 && ctx.Err() != nil {
			return ScanResult{}, ctx.Err()
		}
		if i > 0 && int(entry.Parent) >= len(raw.Entries) {
			return ScanResult{}, ErrDiskIndexCorrupt
		}
		parent := entry.Parent
		if i == 0 {
			parent = 0
		}
		entries[i] = TreeIndexEntry{
			Parent: parent,
			Name:   entry.Name,
			IsDir:  entry.IsDir,
			Size:   entry.Size,
			Used:   true,
			Mtime:  uint64(entry.Mtime),
		}
	}
	tree := NewSizeTree(volume, entries)
	tree.ntfs = true
	if len(raw.Incomplete) > 0 {
		tree.SetBlockedSubtrees(raw.Incomplete)
	}
	result := ScanResult{
		Volume:    volume,
		Tree:      tree,
		ElapsedMS: uint64(time.Since(started).Milliseconds()),
	}
	refreshDiskScanTotals(&result)
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	return result, nil
}

func windowsIgnoredIndexPath(path, mount string) bool {
	if path == "" || mount == "" {
		return true
	}
	pathKey := diskIndexPathKey(path)
	mountKey := diskIndexPathKey(mount)
	if !pathWithin(pathKey, mountKey) {
		return true
	}
	rel, err := filepath.Rel(mountKey, pathKey)
	if err != nil || rel == "." || rel == "" {
		return false
	}
	first, _, _ := strings.Cut(rel, string(filepath.Separator))
	return IsNTFSMetaName(first) || first == "$usnjrnl"
}
