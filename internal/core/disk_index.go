package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

var (
	ErrDiskIndexRebuildNeeded = errors.New("disk index needs an interactive rebuild")
	ErrSourceUnavailable      = errors.New("disk index source unavailable")
)

type IndexWatermark struct {
	Position uint64
	Identity uint64
}

type IndexChanges struct {
	Paths, MustRescan []string
	Watermark         IndexWatermark
	RequiresFullScan  bool
	FullScanReason    string
	RawEventCount     int
	Incomplete        bool
}

type DiskIndexSource interface {
	Current(volume VolumeID) (IndexWatermark, error)
	Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error)
	Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error)
	CanonicalPath(path string) string
	IgnoredPath(path, mount string) bool
}

type diskIndexWriter interface {
	Load(VolumeID) (*LoadedDiskIndex, error)
	SaveWatermark(VolumeID, *SizeTree, IndexWatermark) (DiskIndexSaveResult, error)
	PersistIncrementalWatermark(VolumeID, *SizeTree, IndexWatermark) (DiskIndexSaveResult, error)
}

type volumeIndex struct {
	gate      chan struct{}
	cached    *ScanResult
	watermark IndexWatermark
	persist   indexPersistence
}

// DiskIndex shares immutable per-volume snapshots across scan, search and disk
// views. Consumers must clone before mutation, then Remember the replacement.
// Background refresh can replay history but cannot initiate a full-volume rebuild.
type DiskIndex struct {
	cache   *DiskIndexCache
	writer  diskIndexWriter
	source  DiskIndexSource
	ctx     context.Context
	cancel  context.CancelFunc
	ticker  sync.Once
	mu      sync.Mutex
	volumes map[string]*volumeIndex
}

// NewDiskIndexWithCache creates a multi-volume disk index owner backed by the
// given cache and platform source.
func NewDiskIndexWithCache(ctx context.Context, cache *DiskIndexCache, source DiskIndexSource) *DiskIndex {
	ctx, cancel := context.WithCancel(ctx)
	return &DiskIndex{
		cache:   cache,
		writer:  cache,
		source:  source,
		ctx:     ctx,
		cancel:  cancel,
		volumes: make(map[string]*volumeIndex),
	}
}

func diskIndexPathKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func diskIndexPathWithin(path, root string) bool {
	return pathWithin(diskIndexPathKey(path), diskIndexPathKey(root))
}

func canonicalIndexPath(source DiskIndexSource, path string) string {
	if source == nil {
		return filepath.Clean(path)
	}
	return source.CanonicalPath(path)
}

func ignoredIndexPath(source DiskIndexSource, path, mount string) bool {
	if source == nil {
		return false
	}
	return source.IgnoredPath(path, mount)
}

func (m *DiskIndex) volumeEntry(volume VolumeID) *volumeIndex {
	key := diskIndexPathKey(volume.Mount)
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.volumes[key]; ok {
		return v
	}
	v := &volumeIndex{
		gate:    make(chan struct{}, 1),
		persist: indexPersistence{changed: make(chan struct{})},
	}
	m.volumes[key] = v
	return v
}

func (m *DiskIndex) lookupVolumeEntry(volume VolumeID) *volumeIndex {
	key := diskIndexPathKey(volume.Mount)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.volumes[key]
}

func (m *DiskIndex) snapshotVolumeEntries() []*volumeIndex {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries := make([]*volumeIndex, 0, len(m.volumes))
	for _, v := range m.volumes {
		entries = append(entries, v)
	}
	return entries
}

// Close cancels the idle ticker and in-flight work without blocking the UI on a
// native syscall. Load's caller context and the owner's lifetime both apply.
func (m *DiskIndex) Close() { m.cancel() }

// Peek returns only an already-loaded snapshot without waiting for a scan.
func (m *DiskIndex) Peek(volume VolumeID) *ScanResult {
	if m.ctx.Err() != nil {
		return nil
	}
	v := m.lookupVolumeEntry(volume)
	if v == nil {
		return nil
	}
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	default:
		return nil
	}
	m.adoptPersisted(v)
	return v.cached
}

// Cached returns an existing snapshot for estimates without starting a scan or
// replay. Only Load may initiate an interactive rebuild.
func (m *DiskIndex) Cached(ctx context.Context, volume VolumeID) (*ScanResult, error) {
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer cancel()
	defer stop()
	v := m.volumeEntry(volume)
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.adoptPersisted(v)
	if v.cached != nil {
		m.startTicker()
		return v.cached, nil
	}
	loaded, err := m.cache.Load(volume)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.cached, v.watermark = &loaded.Scan, loaded.Watermark()
	m.startTicker()
	return v.cached, nil
}

func (m *DiskIndex) Load(ctx context.Context, volume VolumeID) (*ScanResult, error) {
	started := time.Now()
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer cancel()
	defer stop()
	v := m.volumeEntry(volume)
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	log.Printf("[disk index] phase=wait duration=%s", time.Since(started).Round(time.Millisecond))
	var previous *ScanResult
	var prevWM IndexWatermark
	m.adoptPersisted(v)
	if v.cached != nil {
		previous, prevWM = v.cached, v.watermark
	} else {
		cacheStarted := time.Now()
		loaded, err := m.cache.Load(volume)
		log.Printf("[disk index] phase=cache-read duration=%s error=%v", time.Since(cacheStarted).Round(time.Millisecond), err)
		if err == nil {
			previous, prevWM = &loaded.Scan, loaded.Watermark()
		}
	}
	var scan *ScanResult
	var nextWM IndexWatermark
	var err error
	if previous == nil {
		scan, nextWM, err = m.full(ctx, v, volume)
	} else {
		scan, nextWM, err = m.refresh(ctx, v, previous, prevWM, false)
	}
	if err != nil {
		if errors.Is(err, ErrSourceUnavailable) && previous != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if v.cached == nil {
				v.cached, v.watermark = previous, prevWM
			}
			stale := *previous
			stale.Stale = true
			return &stale, nil
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.cached, v.watermark = scan, nextWM
	m.startTicker()
	return scan, nil
}

// Keep a cache-first owner eligible for the same background replay as Load.
func (m *DiskIndex) startTicker() {
	m.ticker.Do(func() {
		go func() {
			ticker := time.NewTicker(15 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-m.ctx.Done():
					return
				case <-ticker.C:
					if _, err := m.Advance(m.ctx); err != nil && !errors.Is(err, ErrDiskIndexRebuildNeeded) && !errors.Is(err, ErrSourceUnavailable) && !errors.Is(err, context.Canceled) {
						log.Printf("[disk index] background replay: %v", err)
					}
				}
			}
		}()
	})
}

// Advance skips busy or never-loaded volumes. It never performs initial
// discovery, waits behind a user scan, or turns replay failure into a full scan.
func (m *DiskIndex) Advance(ctx context.Context) (bool, error) {
	if err := m.ctx.Err(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer cancel()
	defer stop()
	entries := m.snapshotVolumeEntries()
	anyAdvanced := false
	var errs []error
	for _, v := range entries {
		if err := ctx.Err(); err != nil {
			return anyAdvanced, err
		}
		advanced, err := m.advanceVolume(ctx, v)
		if advanced {
			anyAdvanced = true
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return anyAdvanced, err
			}
			errs = append(errs, err)
		}
	}
	return anyAdvanced, errors.Join(errs...)
}

func (m *DiskIndex) advanceVolume(ctx context.Context, v *volumeIndex) (bool, error) {
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	default:
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.adoptPersisted(v)
	if v.cached == nil {
		return false, nil
	}
	scan, wm, err := m.refresh(ctx, v, v.cached, v.watermark, true)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	advanced := wm != v.watermark
	v.cached, v.watermark = scan, wm
	return advanced, nil
}

func (m *DiskIndex) Remember(ctx context.Context, scan *ScanResult) error {
	if scan == nil || scan.Tree == nil {
		return ErrDiskIndexCorrupt
	}
	v := m.volumeEntry(scan.Volume)
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	case <-ctx.Done():
		return ctx.Err()
	case <-m.ctx.Done():
		return m.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	m.adoptPersisted(v)
	if v.cached == nil {
		v.watermark = IndexWatermark{}
	}
	v.cached = scan
	return nil
}

func (m *DiskIndex) full(ctx context.Context, v *volumeIndex, volume VolumeID) (*ScanResult, IndexWatermark, error) {
	// Capture before walking, so writes during the scan are replayed next time.
	wm, err := m.source.Current(volume)
	if err != nil {
		return nil, IndexWatermark{}, err
	}
	scanStarted := time.Now()
	log.Printf("[disk index] phase=full-scan started")
	scan, err := m.source.Scan(ctx, volume, false)
	log.Printf("[disk index] phase=full-scan duration=%s spill=%v error=%v", time.Since(scanStarted).Round(time.Millisecond), scan.Spill != nil, err)
	if err != nil {
		return nil, IndexWatermark{}, err
	}
	persisted := false
	// A scan past the spill threshold comes back without a tree: the raw records
	// are on disk and this is the only place that both owns the cache and knows
	// the event checkpoint captured before the walk.
	if scan.Spill != nil {
		defer scan.Spill.Remove()
		spillStarted := time.Now()
		built, err := BuildMacWalkSpillIndexWatermark(m.cache, volume, scan.SpillRoot, scan.Spill, scan.SpillBlocked, wm)
		log.Printf("[disk index] phase=spill-build duration=%s error=%v", time.Since(spillStarted).Round(time.Millisecond), err)
		if err != nil {
			return nil, IndexWatermark{}, err
		}
		built.ElapsedMS = scan.ElapsedMS
		scan = *built
		persisted = true
	}
	if scan.Tree == nil || !scan.Tree.Valid(0) {
		return nil, IndexWatermark{}, ErrDiskIndexCorrupt
	}
	if err := ctx.Err(); err != nil {
		return nil, IndexWatermark{}, err
	}
	if !persisted {
		m.queuePersistence(v, &scan, wm, false)
	} else if _, err := m.cache.PruneOrphans(volume); err != nil {
		log.Printf("[disk index] retired cache pruning: %v", err)
	}
	return &scan, wm, nil
}

const (
	interactiveReplayMaxRounds = 4
	interactiveReplayBudget    = 15 * time.Second
)

func (m *DiskIndex) refresh(ctx context.Context, v *volumeIndex, original *ScanResult, since IndexWatermark, background bool) (*ScanResult, IndexWatermark, error) {
	rebuild := func(reason string) (*ScanResult, IndexWatermark, error) {
		log.Printf("[disk index] phase=rebuild reason=%s background=%v", reason, background)
		if err := ctx.Err(); err != nil {
			return nil, since, err
		}
		if background {
			return nil, since, ErrDiskIndexRebuildNeeded
		}
		return m.full(ctx, v, original.Volume)
	}
	current, err := m.source.Current(original.Volume)
	if errors.Is(err, ErrSourceUnavailable) {
		return nil, since, err
	}
	if err != nil || current.Identity != since.Identity || current.Position < since.Position {
		return rebuild(fmt.Sprintf("watermark current=%+v since=%+v error=%v", current, since, err))
	}
	// IDs are global sequence numbers, not a count of changes under this root.
	// Let the bounded replay report actual history loss and delivered progress.
	// Interactive loads loop boundedly when a single replay hits its cap so
	// callers catch up instead of stopping on a half-replayed snapshot.
	maxRounds := 1
	if !background {
		maxRounds = interactiveReplayMaxRounds
	}
	deadline := time.Now().Add(interactiveReplayBudget)
	refreshed := original
	wm := since
	for round := 0; round < maxRounds; round++ {
		if round > 0 && (ctx.Err() != nil || !time.Now().Before(deadline)) {
			break
		}
		replayStarted := time.Now()
		changes, err := m.source.Changes(ctx, original.Volume.Mount, wm, m.cache.Root())
		log.Printf("[disk index] phase=event-replay round=%d duration=%s error=%v", round, time.Since(replayStarted).Round(time.Millisecond), err)
		if errors.Is(err, ErrSourceUnavailable) {
			return nil, since, err
		}
		if err != nil || changes == nil {
			return rebuild(fmt.Sprintf("replay error=%v", err))
		}
		log.Printf("[disk index] events round=%d raw=%d paths=%d rescan=%d incomplete=%v reason=%s since=%+v delivered=%+v", round, changes.RawEventCount, len(changes.Paths), len(changes.MustRescan), changes.Incomplete, changes.FullScanReason, wm, changes.Watermark)
		if changes.RequiresFullScan || changes.Watermark.Identity != wm.Identity || changes.Watermark.Position < wm.Position {
			return rebuild("replay " + changes.FullScanReason)
		}
		if len(changes.Paths)+len(changes.MustRescan) > 0 {
			refreshStarted := time.Now()
			updated, err := refreshDiskIndex(ctx, *refreshed, changes, m.source)
			log.Printf("[disk index] phase=apply-events round=%d duration=%s error=%v", round, time.Since(refreshStarted).Round(time.Millisecond), err)
			if errors.Is(err, ErrSourceUnavailable) {
				return nil, since, err
			}
			if err != nil {
				return rebuild(fmt.Sprintf("apply events: %v", err))
			}
			refreshed = &updated
		}
		progressed := changes.Watermark.Position > wm.Position
		wm = changes.Watermark
		if background || !changes.Incomplete || !progressed {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, since, err
	}
	if refreshed != original || wm != since {
		m.queuePersistence(v, refreshed, wm, true)
	}
	return refreshed, wm, nil
}

type lstatOutcome struct {
	info os.FileInfo
	err  error
}

func parallelLstatPaths(ctx context.Context, paths []string) ([]lstatOutcome, error) {
	outcomes := make([]lstatOutcome, len(paths))
	if len(paths) == 0 {
		return outcomes, nil
	}
	if len(paths) == 1 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Lstat(paths[0])
		outcomes[0] = lstatOutcome{info: info, err: err}
		return outcomes, nil
	}
	workerCount := min(8, len(paths))
	jobs := make(chan int, workerCount*2)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				info, err := os.Lstat(paths[i])
				outcomes[i] = lstatOutcome{info: info, err: err}
			}
		})
	}
	for i := range paths {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return outcomes, nil
}

func refreshDiskIndex(ctx context.Context, original ScanResult, changes *IndexChanges, source DiskIndexSource) (ScanResult, error) {
	if original.Tree == nil || changes.RequiresFullScan {
		return ScanResult{}, ErrDiskIndexRebuildNeeded
	}
	mount := original.Volume.Mount
	mountKey := diskIndexPathKey(mount)
	mustSeen := make(map[string]struct{}, len(changes.MustRescan))
	var mustRoots []string
	for _, raw := range changes.MustRescan {
		path := canonicalIndexPath(source, raw)
		key := diskIndexPathKey(path)
		if key == mountKey {
			return ScanResult{}, ErrDiskIndexRebuildNeeded
		}
		if !diskIndexPathWithin(path, mount) || ignoredIndexPath(source, path, mount) {
			continue
		}
		if _, dup := mustSeen[key]; dup {
			continue
		}
		mustSeen[key] = struct{}{}
		mustRoots = append(mustRoots, path)
	}
	mustRoots = coalesceDiskIndexRoots(mustRoots)

	type fileChange struct {
		path        string
		size, mtime uint64
		removed     bool
	}
	var roots, uncertain []string
	var files []fileChange
	classify := func(path string, out lstatOutcome) {
		switch {
		case errors.Is(out.err, os.ErrNotExist):
			files = append(files, fileChange{path: path, removed: true})
		case out.err != nil:
			uncertain = append(uncertain, path)
		case out.info.IsDir():
			roots = append(roots, path)
		default:
			if _, ok := original.Tree.FindNodeByPath(filepath.Dir(path)); !ok {
				roots = append(roots, filepath.Dir(path))
			} else {
				mtime := min(uint64(max(int64(0), out.info.ModTime().Unix())), uint64(math.MaxUint32))
				files = append(files, fileChange{path: path, size: platform.AllocatedFileSize(out.info), mtime: mtime})
			}
		}
	}

	mustOutcomes, err := parallelLstatPaths(ctx, mustRoots)
	if err != nil {
		return ScanResult{}, err
	}
	seen := make(map[string]struct{}, len(mustRoots)+len(changes.Paths))
	coveredByMust := make(diskIndexPathSet, len(mustRoots))
	for i, path := range mustRoots {
		seen[diskIndexPathKey(path)] = struct{}{}
		out := mustOutcomes[i]
		classify(path, out)
		if errors.Is(out.err, os.ErrNotExist) || (out.err == nil && out.info.IsDir()) {
			coveredByMust.add(path)
		}
	}

	candidates := make([]string, 0, len(changes.Paths))
	for _, raw := range changes.Paths {
		if err := ctx.Err(); err != nil {
			return ScanResult{}, err
		}
		path := canonicalIndexPath(source, raw)
		key := diskIndexPathKey(path)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if key == mountKey || !diskIndexPathWithin(path, mount) || ignoredIndexPath(source, path, mount) {
			continue
		}
		if coveredByMust.contains(path) {
			continue
		}
		candidates = append(candidates, path)
	}
	sort.Strings(candidates)
	pathOutcomes, err := parallelLstatPaths(ctx, candidates)
	if err != nil {
		return ScanResult{}, err
	}
	for i, path := range candidates {
		classify(path, pathOutcomes[i])
	}
	roots = coalesceDiskIndexRoots(roots)
	rescanned := make(diskIndexPathSet, len(roots))
	for _, root := range roots {
		rescanned.add(root)
	}
	var estimated uint64
	for _, root := range roots {
		if idx, ok := original.Tree.FindNodeByPath(root); ok {
			estimated = saturatingAdd(estimated, original.Tree.FileCountOf(idx))
		}
	}
	if len(roots) > 20_000 || (estimated > 50_000 && float64(estimated)/float64(max(uint64(1), original.Tree.FileCountOf(0))) > 0.20 && !diskIndexCoversChildren(mount, roots)) {
		return ScanResult{}, ErrDiskIndexRebuildNeeded
	}
	type subtreeResult struct {
		scan *ScanResult
		err  error
	}
	log.Printf("[disk index] phase=subtree-scans roots=%d files=%d estimated=%d", len(roots), len(files), estimated)
	subtreeStarted := time.Now()
	results := make([]subtreeResult, len(roots))
	var workers sync.WaitGroup
	jobs := make(chan int)
	for range min(8, len(roots)) {
		workers.Go(func() {
			for i := range jobs {
				info, err := os.Lstat(roots[i])
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					results[i].err = err
					continue
				}
				if !info.IsDir() {
					results[i].err = ErrDiskIndexRebuildNeeded
					continue
				}
				scan, err := source.Scan(ctx, VolumeFromMountPoint(roots[i]), true)
				results[i] = subtreeResult{&scan, err}
			}
		})
	}
	for i := range roots {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	defer func() {
		for _, result := range results {
			if result.scan != nil && result.scan.Spill != nil {
				result.scan.Spill.Remove()
			}
		}
	}()
	log.Printf("[disk index] phase=subtree-scans duration=%s", time.Since(subtreeStarted).Round(time.Millisecond))
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	denied := 0
	for i, result := range results {
		if errors.Is(result.err, ErrSourceUnavailable) {
			return ScanResult{}, result.err
		}
		if errors.Is(result.err, os.ErrPermission) {
			// The previous subtree is unknown, not absent. Keep it until a
			// successful rescan can replace both its data and coverage.
			uncertain = append(uncertain, roots[i])
			denied++
			if denied <= 5 {
				log.Printf("[disk index] subtree coverage unknown: %q error=%v", roots[i], result.err)
			}
			continue
		}
		if result.err != nil {
			return ScanResult{}, result.err
		}
	}
	if denied > 0 {
		log.Printf("[disk index] unreadable subtrees retained=%d", denied)
	}
	cloneStarted := time.Now()
	updated := original
	updated.Tree = original.Tree.Clone()
	log.Printf("[disk index] phase=clone duration=%s mapped=%v nodes=%d", time.Since(cloneStarted).Round(time.Millisecond), original.Tree.base != nil, original.Tree.nodeCount())
	previousCoverage := updated.Tree.blocked
	updated.Tree.blocked = nil
	cleared := make(diskIndexPathSet)
	for _, change := range files {
		if rescanned.contains(change.path) {
			continue
		}
		if change.removed {
			if idx, ok := updated.Tree.FindNodeByPath(change.path); ok {
				updated.Tree.RemoveSubtreeInplace(idx)
			}
			cleared.add(change.path)
		} else {
			updated.Tree.UpsertFileWithMtime(change.path, change.size, change.mtime)
		}
	}
	for i, root := range roots {
		if results[i].err != nil {
			continue
		}
		subtree := results[i].scan
		if subtree != nil && subtree.Tree == nil && subtree.Spill == nil {
			return ScanResult{}, ErrDiskIndexRebuildNeeded
		}
		parent, ok := updated.Tree.FindNodeByPath(filepath.Dir(root))
		if !ok || !updated.Tree.IsDir(parent) {
			continue
		}
		cleared.add(root)
		if idx, ok := updated.Tree.FindNodeByPath(root); ok {
			updated.Tree.RemoveSubtreeInplace(idx)
		}
		if subtree != nil {
			if subtree.Spill != nil {
				if err := updated.Tree.appendSpillSubtree(ctx, parent, filepath.Base(root), subtree); err != nil {
					return ScanResult{}, err
				}
			} else {
				updated.Tree.AppendSubtree(parent, subtree.Tree, filepath.Base(root))
			}
		}
	}
	// Clear only old gaps. A successfully rescanned subtree may report new
	// gaps under the same root, which must survive publication.
	previousCoverage = slices.DeleteFunc(previousCoverage, func(path string) bool { return cleared.contains(path) })
	updated.Tree.blocked = append(previousCoverage, updated.Tree.blocked...)
	updated.Tree.blocked = append(updated.Tree.blocked, uncertain...)
	rebuildStarted := time.Now()
	updated.Tree.RebuildChildArrays()
	refreshDiskScanTotals(&updated)
	log.Printf("[disk index] phase=rebuild-arrays duration=%s", time.Since(rebuildStarted).Round(time.Millisecond))
	return updated, nil
}

// Keys and queries are canonical absolute volume paths (case-folded on Windows).
// Walking parents preserves component boundaries without comparing every pair.
type diskIndexPathSet map[string]struct{}

func (paths diskIndexPathSet) add(path string) {
	paths[diskIndexPathKey(path)] = struct{}{}
}

func (paths diskIndexPathSet) contains(path string) bool {
	if len(paths) == 0 {
		return false
	}
	path = diskIndexPathKey(path)
	for {
		if _, ok := paths[path]; ok {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func coalesceDiskIndexRoots(roots []string) []string {
	// A trailing separator keeps an ancestor next to its descendants even when
	// a sibling is a lexical prefix extension (a, a-x, a/child).
	sort.Slice(roots, func(i, j int) bool {
		return diskIndexPathKey(roots[i])+string(filepath.Separator) < diskIndexPathKey(roots[j])+string(filepath.Separator)
	})
	kept := roots[:0]
	for _, path := range roots {
		if len(kept) == 0 || !diskIndexPathWithin(path, kept[len(kept)-1]) {
			kept = append(kept, path)
		}
	}
	return kept
}

func diskIndexCoversChildren(mount string, roots []string) bool {
	entries, err := os.ReadDir(mount)
	if err != nil {
		return false
	}
	count := 0
	for _, entry := range entries {
		path := filepath.Join(mount, entry.Name())
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			count++
			if !slices.ContainsFunc(roots, func(root string) bool { return diskIndexPathWithin(path, root) }) {
				return false
			}
		}
	}
	return count > 0
}

func refreshDiskScanTotals(scan *ScanResult) {
	scan.TotalSize = scan.Tree.SizeOf(0)
	scan.FileCount = scan.Tree.FileCountOf(0)
	scan.DirCount = scan.Tree.CountUsedDirs()
	scan.RecordsRead = saturatingAdd(scan.FileCount, scan.DirCount)
	scan.RecordsExpected = scan.RecordsRead
	scan.UniqueSize, scan.UniqueFiles = scan.TotalSize, scan.FileCount
}
