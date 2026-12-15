package core

import (
	"context"
	"io/fs"
	"math"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func init() {
	diskindex.SetPolicy(diskindex.Policy{
		IsProtected:    IsProtected,
		WhitelistPaths: CurrentWhitelist,
		WindowsDir:     cleaner.WindowsSystemDir,
		ReleaseMemory:  ReleaseMemoryToOS,
	})
}

type (
	DirUsage            = diskindex.DirUsage
	DiskIndex           = diskindex.DiskIndex
	DiskIndexCache      = diskindex.DiskIndexCache
	DiskIndexMetadata   = diskindex.DiskIndexMetadata
	DiskIndexSaveResult = diskindex.DiskIndexSaveResult
	DiskIndexSource     = diskindex.DiskIndexSource
	DiskResult          = diskindex.DiskResult
	DiskSelectionState  = diskindex.DiskSelectionState
	DuplicateCandidate  = diskindex.DuplicateCandidate
	FSIndexEngine       = diskindex.FSIndexEngine
	FileIndexQuery      = diskindex.FileIndexQuery
	IndexChanges        = diskindex.IndexChanges
	IndexWatermark      = diskindex.IndexWatermark
	IndexedFile         = diskindex.IndexedFile
	LoadedDiskIndex     = diskindex.LoadedDiskIndex
	NamePattern         = diskindex.NamePattern
	Node                = diskindex.Node
	PathMeasurement     = diskindex.PathMeasurement
	PruneProof          = diskindex.PruneProof
	QueryFilter         = diskindex.QueryFilter
	ScanResult          = diskindex.ScanResult
	SearchHit           = diskindex.SearchHit
	SizeTree            = diskindex.SizeTree
	SubtreeFile         = diskindex.SubtreeFile
	TreeIndexEntry      = diskindex.TreeIndexEntry
	TreeSnapshotEntry   = diskindex.TreeSnapshotEntry
	Usage               = diskindex.Usage
	VolumeID            = diskindex.VolumeID
)

var (
	ErrDiskIndexCorrupt       = diskindex.ErrDiskIndexCorrupt
	ErrDiskIndexIncomplete    = diskindex.ErrDiskIndexIncomplete
	ErrDiskIndexRebuildNeeded = diskindex.ErrDiskIndexRebuildNeeded
	ErrDiskIndexStale         = diskindex.ErrDiskIndexStale
	ErrJournalUnavailable     = diskindex.ErrJournalUnavailable
	ErrSourceUnavailable      = diskindex.ErrSourceUnavailable
)

const (
	DiskIndexDeltaCompactThreshold = diskindex.DiskIndexDeltaCompactThreshold
	PruneProofExact                = diskindex.PruneProofExact
	PruneProofMultiLink            = diskindex.PruneProofMultiLink
	PruneProofUnknown              = diskindex.PruneProofUnknown
	RootNode                       = diskindex.RootNode
)

func BuildMFTScanResult(ctx context.Context, raw platform.MFTScanResult, topN int) (ScanResult, error) {
	return diskindex.BuildMFTScanResult(ctx, raw, topN)
}

func BuildMacWalkScanResult(ctx context.Context, raw platform.MacWalkResult) (ScanResult, error) {
	return diskindex.BuildMacWalkScanResult(ctx, raw)
}

func BuildMacWalkSpillIndex(cache *DiskIndexCache, volume VolumeID, rootName string, spill *platform.MacWalkSpill, blocked []string, lastEventID uint64) (*ScanResult, error) {
	return diskindex.BuildMacWalkSpillIndex(cache, volume, rootName, spill, blocked, lastEventID)
}

func BuildMacWalkSpillIndexWatermark(cache *DiskIndexCache, volume VolumeID, rootName string, spill *platform.MacWalkSpill, blocked []string, wm IndexWatermark) (*ScanResult, error) {
	return diskindex.BuildMacWalkSpillIndexWatermark(cache, volume, rootName, spill, blocked, wm)
}

func DiskIndexCacheRoot() (string, error) { return diskindex.DiskIndexCacheRoot() }
func IsDeclutterIgnoredDirName(name string) bool {
	return diskindex.IsDeclutterIgnoredDirName(name)
}
func IsIgnoredDirName(name string) bool { return diskindex.IsIgnoredDirName(name) }
func IsPhotoIgnoredDirName(name string, ruleList func(string, string) []string) bool {
	return diskindex.IsPhotoIgnoredDirName(name, ruleList)
}
func NewDiskIndexCache(root string) (*DiskIndexCache, error) {
	return diskindex.NewDiskIndexCache(root)
}
func NewDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache, source DiskIndexSource) *DiskIndex {
	return diskindex.NewDiskIndexWithCache(ctx, cache, source)
}
func NewDiskSelectionState() *DiskSelectionState     { return diskindex.NewDiskSelectionState() }
func NewFSIndexEngine(tree *SizeTree) *FSIndexEngine { return diskindex.NewFSIndexEngine(tree) }
func NewFSIndexEngineWithSlots(tree *SizeTree, slots chan struct{}) *FSIndexEngine {
	return diskindex.NewFSIndexEngineWithSlots(tree, slots)
}
func NewQueryFilter(roots []string) QueryFilter            { return diskindex.NewQueryFilter(roots) }
func NewSizeTree(v VolumeID, e []TreeIndexEntry) *SizeTree { return diskindex.NewSizeTree(v, e) }
func ParseNamePattern(query string) NamePattern            { return diskindex.ParseNamePattern(query) }
func ScanDirectory(ctx context.Context, root string, progress func(Usage)) (DiskResult, error) {
	return diskindex.ScanDirectory(ctx, root, progress)
}
func SizeTreeFromSnapshot(volume VolumeID, snapshot []TreeSnapshotEntry) *SizeTree {
	return diskindex.SizeTreeFromSnapshot(volume, snapshot)
}
func VolumeFromDriveLetter(letter byte) VolumeID { return diskindex.VolumeFromDriveLetter(letter) }
func VolumeFromMountPoint(mount string) VolumeID { return diskindex.VolumeFromMountPoint(mount) }
func VolumeFromMountPointWithLabel(mount, label string) VolumeID {
	return diskindex.VolumeFromMountPointWithLabel(mount, label)
}

func pathWithin(path, root string) bool        { return diskindex.PathWithin(path, root) }
func allocatedBytes(info fs.FileInfo) uint64   { return diskindex.AllocatedBytes(info) }
func newMeasurementSlots() chan struct{}       { return diskindex.NewMeasurementSlots() }
func asciiEqFoldBytes(a []byte, b string) bool { return diskindex.ASCIIEqFoldBytes(a, b) }
func measurePathShared(ctx context.Context, path string, slots chan struct{}) (PathMeasurement, bool) {
	return diskindex.MeasurePathShared(ctx, path, slots)
}

func saturatingAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

func saturatingSub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}
