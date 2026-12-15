package diskindex

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

var (
	ErrDiskIndexCorrupt    = errors.New("invalid disk index")
	ErrDiskIndexIncomplete = errors.New("incomplete disk index cannot be persisted")
	ErrDiskIndexStale      = errors.New("disk index event watermark is stale")
)

const (
	DiskIndexDeltaCompactThreshold    = 200_000
	diskIndexDeltaCompactMaxThreshold = 1_000_000
)

var diskIndexDeltaCompactThreshold = DiskIndexDeltaCompactThreshold

// diskIndexCompactThreshold scales the delta budget with base size (up to 10%
// of base nodes, capped at 1M) while keeping DiskIndexDeltaCompactThreshold as
// the floor for small bases. This prevents a multi-million-node base (~330 MiB)
// from rewriting completely on every ~3–5 MiB incremental delta.
func diskIndexCompactThreshold(baseNodes int) int {
	return min(diskIndexDeltaCompactMaxThreshold, max(diskIndexDeltaCompactThreshold, baseNodes/10))
}

// DiskIndexCache owns paths, not trees. Callers must serialize tree mutation
// with Load/Save/PersistIncremental. Publication is serialized both in-process
// and across processes via per-volume .lock files, while reads stay strictly
// read-only.
type DiskIndexCache struct{ root string }

// DiskIndexCacheRoot is also the path FSEvents must exclude from observation.
// It does not create directories. The environment override includes empty values
// only as an error, never as permission to write to the working directory.
func DiskIndexCacheRoot() (string, error) {
	if root, ok := os.LookupEnv("QUICKCLEANER_CACHE_DIR"); ok {
		if root == "" {
			return "", errors.New("empty QUICKCLEANER_CACHE_DIR")
		}
		return filepath.Abs(root)
	}
	data, ok := platform.UserDataDir()
	if !ok || data == "" {
		return "", errors.New("trusted user data directory unavailable")
	}
	return filepath.Join(data, "QuickCleaner"), nil
}

// NewDiskIndexCache uses the explicit root, or DiskIndexCacheRoot if empty.
// Construction and reads never create or write the cache directory.
func NewDiskIndexCache(root string) (*DiskIndexCache, error) {
	var err error
	if root == "" {
		root, err = DiskIndexCacheRoot()
	} else {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		return nil, err
	}
	return &DiskIndexCache{root: root}, nil
}

func (c *DiskIndexCache) Root() string { return c.root }
func (c *DiskIndexCache) Paths(volume VolumeID) (base, delta string) {
	stem := "scan-index-" + hex.EncodeToString([]byte(volume.Mount))
	return filepath.Join(c.root, stem+".bin"), filepath.Join(c.root, stem+".delta.bin")
}

type DiskIndexMetadata struct {
	LastEventID, WatermarkIdentity, ScannedAt, FileCount, DirCount, TotalSize uint64
}

func (m DiskIndexMetadata) Watermark() IndexWatermark {
	return IndexWatermark{Position: m.LastEventID, Identity: m.WatermarkIdentity}
}

type LoadedDiskIndex struct {
	Scan ScanResult
	DiskIndexMetadata
	BaseChecksum uint64
	DeltaApplied bool
	// A bad delta never partially modifies Scan. The usable base watermark is
	// returned instead, so the caller can replay events from that older point.
	DeltaError error
}

type DiskIndexSaveResult struct {
	DiskIndexMetadata
	BaseChecksum uint64
	Delta        bool
	Compacted    bool
}

var diskIndexWrites = struct {
	// Write lock serializes cross-volume cache maintenance (PruneOrphansKeeping)
	// and test watermark resets; per-volume Load/persist/PublishSpill take RLock
	// plus their per-volume mutex so background saves on one volume never block
	// cache loads on another volume.
	sync.RWMutex
	mu         sync.Mutex
	volumes    map[string]*sync.Mutex
	watermarks map[string]IndexWatermark
}{}

func init() {
	diskIndexWrites.volumes = make(map[string]*sync.Mutex)
	diskIndexWrites.watermarks = make(map[string]IndexWatermark)
}

var diskIndexLockTimeout = 10 * time.Second

func lockDiskIndexVolume(base string) func() {
	diskIndexWrites.RLock()
	diskIndexWrites.mu.Lock()
	volMu := diskIndexWrites.volumes[base]
	if volMu == nil {
		volMu = &sync.Mutex{}
		diskIndexWrites.volumes[base] = volMu
	}
	diskIndexWrites.mu.Unlock()
	volMu.Lock()
	return func() {
		volMu.Unlock()
		diskIndexWrites.RUnlock()
	}
}

func lockDiskIndexVolumeWrite(base string) (func(), error) {
	unlockInProc := lockDiskIndexVolume(base)
	fileLock, err := platform.LockFileWait(base+".lock", diskIndexLockTimeout)
	if err != nil {
		unlockInProc()
		return nil, err
	}
	return func() {
		_ = fileLock.Close()
		unlockInProc()
	}, nil
}

func getDiskIndexWatermark(base string) (IndexWatermark, bool) {
	diskIndexWrites.mu.Lock()
	wm, ok := diskIndexWrites.watermarks[base]
	diskIndexWrites.mu.Unlock()
	return wm, ok
}

func setDiskIndexWatermark(base string, wm IndexWatermark) {
	diskIndexWrites.mu.Lock()
	diskIndexWrites.watermarks[base] = wm
	diskIndexWrites.mu.Unlock()
}

func watermarkIsStale(next, prev IndexWatermark) bool {
	return next.Identity == prev.Identity && next.Position < prev.Position
}

func (c *DiskIndexCache) Load(volume VolumeID) (*LoadedDiskIndex, error) {
	base, _ := c.Paths(volume)
	unlock := lockDiskIndexVolume(base)
	defer unlock()
	return c.load(volume)
}

func (c *DiskIndexCache) load(volume VolumeID) (*LoadedDiskIndex, error) {
	base, delta := c.Paths(volume)
	out, err := c.loadBase(base, base, delta, volume)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	return c.recoverRetiredBase(base, delta, volume)
}

func (c *DiskIndexCache) loadBase(loadPath, formalBase, delta string, volume VolumeID) (*LoadedDiskIndex, error) {
	mapped, mapErr := mapDiskIndex(loadPath)
	defer runtime.KeepAlive(mapped)
	var b []byte
	var err error
	if mapErr == nil {
		b = mapped.bytes()
	} else {
		b, err = readDiskIndexRegular(loadPath)
		if err != nil {
			return nil, err
		}
	}
	decoded, err := decodeDiskIndexWithMapping(b, volume, mapped)
	if err != nil {
		if mapped != nil {
			mapped.close()
		}
		return nil, err
	}
	if mapped != nil {
		mapped.releasePages()
	}
	baseIdentity, err := restoreDiskIndexCoverage(formalBase, b, decoded.tree, decoded.checksum, decoded.meta.LastEventID, false)
	if err != nil {
		if mapErr == nil {
			mapped.close()
		}
		return nil, err
	}
	decoded.meta.WatermarkIdentity = baseIdentity
	tree, meta := decoded.tree, decoded.meta
	out := &LoadedDiskIndex{BaseChecksum: decoded.checksum}
	if d, e := readDiskIndexRegular(delta); e == nil {
		candidate, dm, e := decodeDiskIndexDelta(d, decoded)
		if e == nil {
			var deltaIdentity uint64
			deltaIdentity, e = restoreDiskIndexCoverage(delta, d, candidate, decoded.checksum, dm.LastEventID, true)
			if e == nil && deltaIdentity != baseIdentity {
				e = fmt.Errorf("%w: delta watermark identity mismatch", ErrDiskIndexIncomplete)
			}
			if e == nil {
				dm.WatermarkIdentity = deltaIdentity
			}
		}
		if e == nil {
			tree, meta, out.DeltaApplied = candidate, dm, true
		} else {
			out.DeltaError = e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		out.DeltaError = e
	}
	if meta.TotalSize == 0 {
		meta.TotalSize = tree.SizeOf(0)
	}
	// Heal historical APFS firmlink duplicate indexes without treating absent
	// nodes as authoritative evidence of filesystem absence.
	if volume.Mount == "/" {
		if idx, ok := tree.FindNodeByPath("/System/Volumes/Data"); ok {
			tree.RemoveSubtreeInplace(idx)
			meta.FileCount, meta.DirCount, meta.TotalSize = tree.CountUsedFiles(), tree.CountUsedDirs(), tree.SizeOf(0)
		}
	}
	out.DiskIndexMetadata = meta
	fileCount := tree.FileCountOf(0)
	uniqueFiles := meta.FileCount
	uniqueSize := tree.UniqueFileSize()
	n := saturatingAdd(fileCount, meta.DirCount)
	out.Scan = ScanResult{
		Volume:          volume,
		Tree:            tree,
		TotalSize:       meta.TotalSize,
		FileCount:       fileCount,
		DirCount:        meta.DirCount,
		RecordsRead:     n,
		RecordsExpected: n,
		UniqueSize:      uniqueSize,
		UniqueFiles:     uniqueFiles,
	}
	return out, nil
}

// recoverRetiredBase restores the newest valid retired base when a crash
// happened between renaming the active base aside and publishing its replacement
// on Windows.
func (c *DiskIndexCache) recoverRetiredBase(base, delta string, volume VolumeID) (*LoadedDiskIndex, error) {
	dir := filepath.Dir(base)
	baseName := filepath.Base(base)
	prefix := baseName + ".retired-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, os.ErrNotExist
	}
	bestPath := ""
	var bestEvent, bestScannedAt uint64
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		formal, ok := diskIndexRetiredName(name)
		if !ok || formal != baseName {
			continue
		}
		cand := filepath.Join(dir, name)
		b, readErr := readDiskIndexRegular(cand)
		if readErr != nil {
			continue
		}
		decoded, decErr := decodeDiskIndex(b, volume)
		if decErr != nil {
			continue
		}
		if _, covErr := restoreDiskIndexCoverage(base, b, decoded.tree, decoded.checksum, decoded.meta.LastEventID, false); covErr != nil {
			continue
		}
		if bestPath == "" || decoded.meta.LastEventID > bestEvent || (decoded.meta.LastEventID == bestEvent && decoded.meta.ScannedAt > bestScannedAt) {
			bestPath = cand
			bestEvent = decoded.meta.LastEventID
			bestScannedAt = decoded.meta.ScannedAt
		}
	}
	if bestPath == "" {
		return nil, os.ErrNotExist
	}
	if renameErr := os.Rename(bestPath, base); renameErr == nil {
		_ = syncDiskIndexDirectory(base)
		return c.loadBase(base, base, delta, volume)
	}
	return c.loadBase(bestPath, base, delta, volume)
}

// Save atomically publishes a compact Rust-v7 base and invalidates its delta.
// Unknown coverage is preserved in a checksum-bound required sidecar.
func (c *DiskIndexCache) Save(volume VolumeID, tree *SizeTree, lastEventID uint64) (DiskIndexSaveResult, error) {
	return c.SaveWatermark(volume, tree, IndexWatermark{Position: lastEventID})
}

// SaveWatermark atomically publishes a compact v7 base bound to a full watermark.
func (c *DiskIndexCache) SaveWatermark(volume VolumeID, tree *SizeTree, watermark IndexWatermark) (DiskIndexSaveResult, error) {
	return c.persist(volume, tree, watermark, false)
}

// PersistIncremental replaces the cumulative Rust-v1 overlay when stable slots
// still match the base, including metadata-only updates. Otherwise it compacts.
// A tree loaded from a mapped base keeps that base; its edits are overrides, so
// the diff reads the mapping instead of a second heap copy of every record.
func (c *DiskIndexCache) PersistIncremental(volume VolumeID, tree *SizeTree, lastEventID uint64) (DiskIndexSaveResult, error) {
	return c.PersistIncrementalWatermark(volume, tree, IndexWatermark{Position: lastEventID})
}

// PersistIncrementalWatermark persists an incremental overlay bound to a full
// watermark. A watermark identity change always compacts to a fresh base.
func (c *DiskIndexCache) PersistIncrementalWatermark(volume VolumeID, tree *SizeTree, watermark IndexWatermark) (DiskIndexSaveResult, error) {
	return c.persist(volume, tree, watermark, true)
}

func (c *DiskIndexCache) persist(volume VolumeID, tree *SizeTree, wm IndexWatermark, incremental bool) (DiskIndexSaveResult, error) {
	var result DiskIndexSaveResult
	if tree == nil || tree.prunedHardLinks != nil {
		return result, ErrDiskIndexIncomplete
	}
	if tree.volume.Mount != volume.Mount {
		return result, fmt.Errorf("%w: volume mismatch", ErrDiskIndexCorrupt)
	}
	if _, _, err := canonicalDiskIndexCoverage(volume.Mount, tree.blocked); err != nil {
		return result, err
	}
	if err := os.MkdirAll(c.root, 0o700); err != nil {
		return result, err
	}
	base, delta := c.Paths(volume)
	unlock, err := lockDiskIndexVolumeWrite(base)
	if err != nil {
		return result, err
	}
	defer unlock()
	if prev, ok := getDiskIndexWatermark(base); ok && watermarkIsStale(wm, prev) {
		return result, ErrDiskIndexStale
	}
	// Before the whole-tree validation below: skipping it is the point.
	if incremental {
		if r, ok, err := c.persistOverrides(volume, tree, wm, base, delta); ok {
			return r, err
		}
	}
	if err := validateDiskTree(tree, false); err != nil {
		return result, err
	}
	previous, loadErr := c.load(volume)
	if loadErr == nil && watermarkIsStale(wm, previous.Watermark()) {
		return result, ErrDiskIndexStale
	}
	meta := DiskIndexMetadata{LastEventID: wm.Position, WatermarkIdentity: wm.Identity, ScannedAt: uint64(time.Now().Unix()), FileCount: tree.CountUsedFiles(), DirCount: tree.CountUsedDirs(), TotalSize: tree.SizeOf(0)}
	result.DiskIndexMetadata = meta
	// A missing-required base sidecar or changed watermark identity cannot be
	// repaired by adding a delta: rewrite a fresh base instead.
	if incremental && loadErr == nil && wm.Identity == previous.WatermarkIdentity {
		if bytes, err := readDiskIndexRegular(base); err == nil {
			if original, err := decodeDiskIndex(bytes, volume); err == nil {
				if d, count, err := encodeDiskIndexDelta(tree, original, meta); err == nil && count <= diskIndexCompactThreshold(original.recordCount()) {
					if err := publishDiskIndexCovered(delta, d, tree, original.checksum, wm, true); err == nil {
						setDiskIndexWatermark(base, wm)
						result.BaseChecksum, result.Delta = original.checksum, true
						return result, nil
					}
				}
			}
		}
	}
	return c.publishBase(volume, tree, meta, incremental)
}

// The caller holds the per-volume cache lock and has validated the snapshot and
// event watermark, either as a full tree or a validated base plus checked edits.
func (c *DiskIndexCache) publishBase(volume VolumeID, tree *SizeTree, meta DiskIndexMetadata, compacted bool) (DiskIndexSaveResult, error) {
	base, delta := c.Paths(volume)
	if result, ok, err := c.publishOrderedBaseMapped(base, delta, volume, tree, meta, compacted); ok {
		return result, err
	}
	result := DiskIndexSaveResult{DiskIndexMetadata: meta}
	b, err := encodeDiskIndex(tree, volume, meta)
	if err != nil {
		return DiskIndexSaveResult{}, err
	}
	wm := meta.Watermark()
	if err := publishDiskIndexCovered(base, b, tree, 0, wm, false); err != nil {
		return DiskIndexSaveResult{}, err
	}
	setDiskIndexWatermark(base, wm)
	result.BaseChecksum, result.Compacted = cacheU64(b, 72), compacted
	// A stale delta is checksum-bound to the previous base and cannot apply even
	// if removal fails. Report the cleanup error; the base is already published.
	if err := os.Remove(delta); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	return result, nil
}

func publishDiskIndex(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".scan-index-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = replaceDiskIndexFile(f.Name(), path); err != nil {
		return err
	}
	return syncDiskIndexDirectory(path)
}

// replaceDiskIndexFile atomically moves tmp into path. On Windows, a file with
// an active read-only MapViewOfFile view cannot be overwritten directly by
// os.Rename; when opened with FILE_SHARE_DELETE, moving the existing regular
// file aside to a retired sibling name lets the replacement succeed while
// existing readers keep their mapping safely intact.
func replaceDiskIndexFile(tmp, path string) error {
	err := os.Rename(tmp, path)
	if err == nil {
		if runtime.GOOS == "windows" {
			cleanupUnlockedRetiredFor(path)
		}
		return nil
	}
	if runtime.GOOS != "windows" {
		return err
	}
	info, statErr := os.Lstat(path)
	if statErr != nil || !info.Mode().IsRegular() || platform.DevEnvStorageIsReparse(info) {
		return err
	}
	var token [8]byte
	if _, randErr := rand.Read(token[:]); randErr != nil {
		return err
	}
	retiredPath := path + ".retired-" + hex.EncodeToString(token[:])
	if moveErr := os.Rename(path, retiredPath); moveErr != nil {
		return err
	}
	if renameErr := os.Rename(tmp, path); renameErr != nil {
		_ = os.Rename(retiredPath, path)
		return renameErr
	}
	// Best-effort cleanup of retired copies whose readers have already closed.
	_ = os.Remove(retiredPath)
	cleanupUnlockedRetiredFor(path)
	return nil
}

func cleanupUnlockedRetiredFor(path string) {
	formalInfo, statErr := os.Lstat(path)
	if statErr != nil || !formalInfo.Mode().IsRegular() || platform.DevEnvStorageIsReparse(formalInfo) {
		return
	}
	dir := filepath.Dir(path)
	prefix := filepath.Base(path) + ".retired-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if _, ok := diskIndexRetiredName(name); !ok {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() || platform.DevEnvStorageIsReparse(info) {
			continue
		}
		_ = os.Remove(candidate)
	}
}

func syncDiskIndexDirectory(path string) error {
	// Sync the directory on Unix so publication survives a power loss too.
	// Windows cannot flush a directory handle opened by os.Open (Access is
	// denied); its rename is already the publication point.
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
