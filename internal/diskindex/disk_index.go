package diskindex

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
	"sync/atomic"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

var (
	ErrDiskIndexRebuildNeeded = errors.New("disk index needs an interactive rebuild")
	ErrSourceUnavailable      = errors.New("disk index source unavailable")
	// ErrJournalUnavailable signals that the live change journal (e.g. NTFS USN)
	// is inactive or unavailable even though full volume scanning may still work.
	ErrJournalUnavailable = errors.New("disk index journal unavailable")
)

type IndexWatermark struct {
	Position uint64
	Identity uint64
}

type IndexChanges struct {
	Paths, MustRescan []string
	// SecurityChanged carries directories that saw ACL/security updates; only
	// directories overlapping known coverage gaps (blocked) are rescanned.
	SecurityChanged  []string
	HardLinkChanged  bool
	Watermark        IndexWatermark
	RequiresFullScan bool
	FullScanReason   string
	RawEventCount    int
	Incomplete       bool
	RootRescanFlags  uint32
}

type DiskIndexSource interface {
	Current(volume VolumeID) (IndexWatermark, error)
	Changes(ctx context.Context, mount string, since IndexWatermark, cacheDir string) (*IndexChanges, error)
	Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error)
	CanonicalPath(path string) string
	IgnoredPath(path, mount string) bool
}

// sizedSubtreeScanner is optionally implemented by native sources that can
// allocate more local workers to large subtrees while staying within their
// process-wide enumeration cap.
type sizedSubtreeScanner interface {
	ScanSubtree(ctx context.Context, volume VolumeID, estimated uint64, totalRoots int) (ScanResult, error)
}

type diskIndexWriter interface {
	Load(VolumeID) (*LoadedDiskIndex, error)
	SaveWatermark(VolumeID, *SizeTree, IndexWatermark) (DiskIndexSaveResult, error)
	PersistIncrementalWatermark(VolumeID, *SizeTree, IndexWatermark) (DiskIndexSaveResult, error)
}

type volumeIndex struct {
	volume           VolumeID
	gate             chan struct{}
	cached           *ScanResult
	watermark        IndexWatermark
	hasWatermark     bool
	needsRebuild     bool
	rebuildSkippedWM IndexWatermark
	// gapRetries marks each blocked directory already retried this session;
	// a gap that still fails is left for the next event-driven pass instead
	// of rescanned forever.
	gapRetries map[string]bool
	persist    indexPersistence
}

// DiskIndex shares immutable per-volume snapshots across scan, search and disk
// views. PrunePaths updates the current snapshot under its volume gate.
// Background refresh can replay history but cannot initiate a full-volume rebuild.
type DiskIndex struct {
	cache    *DiskIndexCache
	writer   diskIndexWriter
	source   DiskIndexSource
	ctx      context.Context
	cancel   context.CancelFunc
	ticker   sync.Once
	mu       sync.Mutex
	volumes  map[string]*volumeIndex
	rebindMu sync.Mutex
	onRebind func(volume VolumeID, oldTree, newTree *SizeTree)
}

// SetRebindHook registers a callback invoked after a persisted base rebind
// replaces a volume's cached tree (for example, swapping a multi-hundred-MB
// heap MFT tree for its zero-heap mapped view). Callers must not block inside
// fn or re-enter the volume gate synchronously.
func (m *DiskIndex) SetRebindHook(fn func(volume VolumeID, oldTree, newTree *SizeTree)) {
	m.rebindMu.Lock()
	m.onRebind = fn
	m.rebindMu.Unlock()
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
	if runtime.GOOS != "windows" && isCleanUnixAbsPath(path) {
		return path
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func splitCleanParentBase(path string) (string, string) {
	if runtime.GOOS != "windows" && isCleanUnixAbsPath(path) && len(path) > 1 {
		if i := strings.LastIndexByte(path, '/'); i >= 0 {
			if i == 0 {
				return "/", path[1:]
			}
			return path[:i], path[i+1:]
		}
	}
	return filepath.Dir(path), filepath.Base(path)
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
		volume:  volume,
		gate:    make(chan struct{}, 1),
		persist: indexPersistence{changed: make(chan struct{})},
	}
	m.volumes[key] = v
	return v
}

func (m *DiskIndex) knownVolumes(extra VolumeID) []VolumeID {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]struct{}, len(m.volumes)+1)
	out := make([]VolumeID, 0, len(m.volumes)+1)
	add := func(vol VolumeID) {
		if vol.Mount == "" {
			return
		}
		key := diskIndexPathKey(vol.Mount)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, vol)
	}
	add(extra)
	for _, v := range m.volumes {
		add(v.volume)
	}
	return out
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
	v.cached, v.watermark, v.hasWatermark = staleDiskSnapshot(&loaded.Scan), loaded.Watermark(), true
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
	prevHasWM := false
	m.adoptPersisted(v)
	if v.cached != nil {
		previous, prevWM, prevHasWM = v.cached, v.watermark, v.hasWatermark
	} else {
		cacheStarted := time.Now()
		loaded, err := m.cache.Load(volume)
		log.Printf("[disk index] phase=cache-read duration=%s error=%v", time.Since(cacheStarted).Round(time.Millisecond), err)
		if err == nil {
			previous, prevWM, prevHasWM = &loaded.Scan, loaded.Watermark(), true
		}
	}
	var scan *ScanResult
	var nextWM IndexWatermark
	var hasWM bool
	var err error
	if previous == nil || !prevHasWM {
		scan, nextWM, hasWM, err = m.full(ctx, v, volume)
	} else {
		scan, nextWM, hasWM, err = m.refresh(ctx, v, previous, prevWM, false)
	}
	if err != nil {
		if errors.Is(err, ErrSourceUnavailable) && previous != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			v.cached, v.watermark, v.hasWatermark = staleDiskSnapshot(previous), prevWM, prevHasWM
			m.startTicker()
			return v.cached, nil
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.cached, v.watermark, v.hasWatermark = scan, nextWM, hasWM
	v.needsRebuild = false
	m.startTicker()
	return scan, nil
}

const (
	backgroundRefreshInterval = 15 * time.Minute
	backgroundCatchUpInterval = 30 * time.Second
	backgroundCatchUpMaxBurst = 6
)

// Keep a cache-first owner eligible for the same background replay as Load.
func (m *DiskIndex) startTicker() {
	m.ticker.Do(func() {
		go func() {
			timer := time.NewTimer(backgroundRefreshInterval)
			defer timer.Stop()
			catchUpBurst := 0
			for {
				select {
				case <-m.ctx.Done():
					return
				case <-timer.C:
					advanced, err := m.advanceScheduled(m.ctx)
					if err != nil && !errors.Is(err, ErrDiskIndexRebuildNeeded) && !errors.Is(err, ErrSourceUnavailable) && !errors.Is(err, ErrJournalUnavailable) && !errors.Is(err, context.Canceled) {
						log.Printf("[disk index] background replay: %v", err)
					}
					nextInterval := backgroundRefreshInterval
					if err == nil && advanced && catchUpBurst < backgroundCatchUpMaxBurst && m.hasIncompleteVolume() {
						catchUpBurst++
						nextInterval = backgroundCatchUpInterval
					} else {
						catchUpBurst = 0
					}
					timer.Reset(nextInterval)
				}
			}
		}()
	})
}

func (m *DiskIndex) hasIncompleteVolume() bool {
	for _, v := range m.snapshotVolumeEntries() {
		select {
		case v.gate <- struct{}{}:
			incomplete := v.cached != nil && v.cached.Incomplete
			<-v.gate
			if incomplete {
				return true
			}
		default:
		}
	}
	return false
}

// Advance skips busy or never-loaded volumes. It never performs initial
// discovery, waits behind a user scan, or turns replay failure into a full scan.
func (m *DiskIndex) Advance(ctx context.Context) (bool, error) {
	return m.advance(ctx, false)
}

// advanceScheduled is used by the periodic background ticker. Volumes that
// already require an interactive rebuild at their current watermark are skipped
// so background ticks do not re-read hundreds of thousands of USN/FSEvents
// records or spam JournalWrapped logs every 15 minutes until Load rebuilds them.
func (m *DiskIndex) advanceScheduled(ctx context.Context) (bool, error) {
	return m.advance(ctx, true)
}

func (m *DiskIndex) advance(ctx context.Context, skipNeedsRebuild bool) (bool, error) {
	if err := m.ctx.Err(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer cancel()
	defer stop()
	entries := m.snapshotVolumeEntries()
	if len(entries) == 0 {
		return false, nil
	}
	if len(entries) == 1 {
		return m.advanceVolume(ctx, entries[0], skipNeedsRebuild)
	}
	type advanceOutcome struct {
		advanced bool
		err      error
	}
	outcomes := make([]advanceOutcome, len(entries))
	var wg sync.WaitGroup
	for i, v := range entries {
		wg.Go(func() {
			if err := ctx.Err(); err != nil {
				outcomes[i] = advanceOutcome{err: err}
				return
			}
			advanced, err := m.advanceVolume(ctx, v, skipNeedsRebuild)
			outcomes[i] = advanceOutcome{advanced: advanced, err: err}
		})
	}
	wg.Wait()
	anyAdvanced := false
	var errs []error
	for _, out := range outcomes {
		if out.advanced {
			anyAdvanced = true
		}
		if out.err != nil {
			if errors.Is(out.err, context.Canceled) || errors.Is(out.err, context.DeadlineExceeded) {
				return anyAdvanced, out.err
			}
			errs = append(errs, out.err)
		}
	}
	return anyAdvanced, errors.Join(errs...)
}

func (m *DiskIndex) advanceVolume(ctx context.Context, v *volumeIndex, skipNeedsRebuild bool) (bool, error) {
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
	if v.cached == nil || !v.hasWatermark {
		return false, nil
	}
	if skipNeedsRebuild && v.needsRebuild && v.watermark == v.rebuildSkippedWM {
		return false, nil
	}
	scan, wm, hasWM, err := m.refresh(ctx, v, v.cached, v.watermark, true)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			v.cached = staleDiskSnapshot(v.cached)
			if errors.Is(err, ErrDiskIndexRebuildNeeded) {
				v.needsRebuild = true
				v.rebuildSkippedWM = v.watermark
			}
		}
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	advanced := wm != v.watermark
	v.cached, v.watermark, v.hasWatermark = scan, wm, hasWM
	v.needsRebuild = false
	return advanced, nil
}

func staleDiskSnapshot(scan *ScanResult) *ScanResult {
	if scan.Stale {
		return scan
	}
	stale := *scan
	stale.Stale = true
	return &stale
}

// PrunePaths clones the volume's current cached snapshot inside v.gate and
// removes confirmed-gone paths from it while keeping v.watermark strictly bound
// to the latest replayed tree. This prevents a stale UI snapshot from
// overwriting a newer background-replayed snapshot with an advanced watermark.
func (m *DiskIndex) PrunePaths(ctx context.Context, volume VolumeID, gone []string, proof PruneProof) (*ScanResult, bool, error) {
	if len(gone) == 0 {
		return nil, false, nil
	}
	v := m.lookupVolumeEntry(volume)
	if v == nil {
		return nil, false, nil
	}
	select {
	case v.gate <- struct{}{}:
		defer func() { <-v.gate }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case <-m.ctx.Done():
		return nil, false, m.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := m.ctx.Err(); err != nil {
		return nil, false, m.ctx.Err()
	}
	m.adoptPersisted(v)
	if v.cached == nil || v.cached.Tree == nil {
		return nil, false, nil
	}
	updated, needsRebuild := v.cached.PruneGonePaths(gone, proof)
	if updated == v.cached {
		return v.cached, false, nil
	}
	if needsRebuild {
		// The pruned view is for display. Continuing replay from it could
		// checkpoint a missing hard-link record under an otherwise valid USN.
		v.hasWatermark = false
	}
	v.cached = updated
	return v.cached, true, nil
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
	if scan.Tree.prunedHardLinks != nil || v.cached == nil || v.cached.Tree != scan.Tree {
		v.watermark = IndexWatermark{}
		v.hasWatermark = false
	}
	v.cached = scan
	return nil
}

func (m *DiskIndex) full(ctx context.Context, v *volumeIndex, volume VolumeID) (*ScanResult, IndexWatermark, bool, error) {
	// Capture before walking, so writes during the scan are replayed next time.
	// If the volume has no active change journal (ErrJournalUnavailable), still
	// perform the full scan without persisting a replayable watermark.
	wm, err := m.source.Current(volume)
	hasWM := true
	if errors.Is(err, ErrJournalUnavailable) {
		wm, hasWM, err = IndexWatermark{}, false, nil
	}
	if err != nil {
		return nil, IndexWatermark{}, false, err
	}
	scanStarted := time.Now()
	log.Printf("[disk index] phase=full-scan started has_watermark=%v", hasWM)
	scan, err := m.source.Scan(ctx, volume, false)
	log.Printf("[disk index] phase=full-scan duration=%s spill=%v error=%v", time.Since(scanStarted).Round(time.Millisecond), scan.Spill != nil, err)
	if err != nil {
		return nil, IndexWatermark{}, false, err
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
			return nil, IndexWatermark{}, false, err
		}
		built.ElapsedMS = scan.ElapsedMS
		scan = *built
		persisted = true
	}
	if scan.Tree == nil || !scan.Tree.Valid(0) {
		return nil, IndexWatermark{}, false, ErrDiskIndexCorrupt
	}
	if err := ctx.Err(); err != nil {
		return nil, IndexWatermark{}, false, err
	}
	scan.Stale = false
	scan.Incomplete = false
	if hasWM {
		if !persisted {
			m.queuePersistence(v, &scan, wm, false)
		} else if _, err := m.cache.PruneOrphansKeeping(m.knownVolumes(volume)...); err != nil {
			log.Printf("[disk index] retired cache pruning: %v", err)
		}
	}
	return &scan, wm, hasWM, nil
}

const (
	interactiveReplayMaxRounds = 4
	interactiveReplayBudget    = 15 * time.Second
)

func (m *DiskIndex) refresh(ctx context.Context, v *volumeIndex, original *ScanResult, since IndexWatermark, background bool) (*ScanResult, IndexWatermark, bool, error) {
	rebuild := func(reason string) (*ScanResult, IndexWatermark, bool, error) {
		log.Printf("[disk index] phase=rebuild reason=%s background=%v", reason, background)
		if err := ctx.Err(); err != nil {
			return nil, since, true, err
		}
		if background {
			return nil, since, true, ErrDiskIndexRebuildNeeded
		}
		return m.full(ctx, v, original.Volume)
	}
	current, err := m.source.Current(original.Volume)
	if errors.Is(err, ErrSourceUnavailable) {
		return nil, since, true, err
	}
	if errors.Is(err, ErrJournalUnavailable) {
		return rebuild("journal-unavailable")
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
	stillIncomplete := original.Incomplete
	for round := 0; round < maxRounds; round++ {
		if round > 0 && (ctx.Err() != nil || !time.Now().Before(deadline)) {
			break
		}
		replayStarted := time.Now()
		changes, err := m.source.Changes(ctx, original.Volume.Mount, wm, m.cache.Root())
		replayDur := time.Since(replayStarted).Round(time.Millisecond)
		if errors.Is(err, ErrSourceUnavailable) {
			log.Printf("[disk index] phase=event-replay round=%d duration=%s error=%v", round, replayDur, err)
			return nil, since, true, err
		}
		if errors.Is(err, ErrJournalUnavailable) {
			log.Printf("[disk index] phase=event-replay round=%d duration=%s error=%v", round, replayDur, err)
			return rebuild("journal-unavailable")
		}
		if err != nil || changes == nil {
			log.Printf("[disk index] phase=event-replay round=%d duration=%s error=%v", round, replayDur, err)
			return rebuild(fmt.Sprintf("replay error=%v", err))
		}
		if changes.RootRescanFlags != 0 {
			log.Printf("[disk index] phase=event-replay round=%d duration=%s raw=%d paths=%d rescan=%d rescan_flags=0x%x sec=%d hardlink=%v incomplete=%v reason=%s since=%+v delivered=%+v", round, replayDur, changes.RawEventCount, len(changes.Paths), len(changes.MustRescan), changes.RootRescanFlags, len(changes.SecurityChanged), changes.HardLinkChanged, changes.Incomplete, changes.FullScanReason, wm, changes.Watermark)
		} else {
			log.Printf("[disk index] phase=event-replay round=%d duration=%s raw=%d paths=%d rescan=%d sec=%d hardlink=%v incomplete=%v reason=%s since=%+v delivered=%+v", round, replayDur, changes.RawEventCount, len(changes.Paths), len(changes.MustRescan), len(changes.SecurityChanged), changes.HardLinkChanged, changes.Incomplete, changes.FullScanReason, wm, changes.Watermark)
		}
		if changes.RequiresFullScan || changes.Watermark.Identity != wm.Identity || changes.Watermark.Position < wm.Position {
			return rebuild("replay " + changes.FullScanReason)
		}
		if changes.HardLinkChanged {
			return rebuild("hard-link-change")
		}
		retry := m.retryableGaps(ctx, v, refreshed.Tree)
		if len(changes.Paths)+len(changes.MustRescan)+len(changes.SecurityChanged)+len(retry) > 0 {
			refreshStarted := time.Now()
			updated, err := refreshDiskIndexWithRetries(ctx, *refreshed, changes, m.source, retry)
			log.Printf("[disk index] phase=apply-events round=%d duration=%s error=%v", round, time.Since(refreshStarted).Round(time.Millisecond), err)
			if errors.Is(err, ErrSourceUnavailable) {
				return nil, since, true, err
			}
			if err != nil {
				return rebuild(fmt.Sprintf("apply events: %v", err))
			}
			refreshed = &updated
		}
		progressed := changes.Watermark.Position > wm.Position
		wm = changes.Watermark
		behindCurrent := wm.Identity == current.Identity && wm.Position < current.Position
		stillIncomplete = changes.Incomplete || behindCurrent
		if background || !changes.Incomplete || !progressed {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, since, true, err
	}
	if refreshed.Incomplete != stillIncomplete || refreshed.Stale {
		copyScan := *refreshed
		copyScan.Incomplete = stillIncomplete
		copyScan.Stale = false
		refreshed = &copyScan
	}
	if refreshed.Tree != original.Tree || wm != since {
		m.queuePersistence(v, refreshed, wm, true)
	}
	return refreshed, wm, true, nil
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
	const chunkSize = 64
	workerCount := min(max(8, runtime.GOMAXPROCS(0)*2), 32, len(paths))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for {
				if ctx.Err() != nil {
					return
				}
				start := int(next.Add(chunkSize) - chunkSize)
				if start >= len(paths) {
					return
				}
				end := min(start+chunkSize, len(paths))
				for i := start; i < end; i++ {
					if i&15 == 0 && ctx.Err() != nil {
						return
					}
					info, err := os.Lstat(paths[i])
					outcomes[i] = lstatOutcome{info: info, err: err}
				}
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return outcomes, nil
}

var diskIndexHardLinkCheck = platform.FileHasCrossDirHardLinksDetail

// retryableGaps returns once-blocked directories worth one rescan: they still
// exist, are readable, and are not cloud placeholders — the same checks the
// walk itself applies, probed live. Each is tried at most once per session;
// permission-denied gaps never enter the rescan set. A gap that no longer
// exists at all (a stale blocked record for a directory since deleted) cannot
// heal itself — no FSEvent will ever name it — so its nearest still-living
// ancestor earns the rescan instead; clearing the ancestor's coverage clears
// every ghost below it.
func (m *DiskIndex) retryableGaps(ctx context.Context, v *volumeIndex, tree *SizeTree) []string {
	if tree == nil {
		return nil
	}
	blocked := tree.BlockedSubtrees()
	if len(blocked) == 0 {
		return nil
	}
	if v.gapRetries == nil {
		v.gapRetries = map[string]bool{}
	}
	var retry []string
	for _, path := range blocked {
		if v.gapRetries[path] || ctx.Err() != nil {
			continue
		}
		if platform.MacWalkGapRetryable(path) {
			v.gapRetries[path] = true
			retry = append(retry, path)
			continue
		}
		if !platform.MacWalkGapGone(path) {
			continue
		}
		for parent := filepath.Dir(path); parent != path && parent != tree.PathOf(0); parent = filepath.Dir(parent) {
			if platform.MacWalkGapRetryable(parent) && !v.gapRetries[parent] {
				v.gapRetries[parent] = true
				retry = append(retry, parent)
				break
			}
		}
	}
	return retry
}

func refreshDiskIndex(ctx context.Context, original ScanResult, changes *IndexChanges, source DiskIndexSource) (ScanResult, error) {
	return refreshDiskIndexWithRetries(ctx, original, changes, source, nil)
}

func refreshDiskIndexWithRetries(ctx context.Context, original ScanResult, changes *IndexChanges, source DiskIndexSource, retry []string) (ScanResult, error) {
	if original.Tree == nil || changes.RequiresFullScan {
		return ScanResult{}, ErrDiskIndexRebuildNeeded
	}
	prepareStarted := time.Now()
	mount := original.Volume.Mount
	mountKey := diskIndexPathKey(mount)
	mustSeen := make(map[string]struct{}, len(changes.MustRescan))
	var mustRoots []string
	for _, raw := range changes.MustRescan {
		path := canonicalIndexPath(source, raw)
		key := diskIndexPathKey(path)
		if key == mountKey {
			log.Printf("[disk index] rebuild-detail reason=must-rescan-mount")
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
	// When ACL/security descriptors change on or around a previously blocked
	// subtree, rescan the blocked root so restored access clears the gap.
	if len(changes.SecurityChanged) > 0 && len(original.Tree.blocked) > 0 {
		for _, raw := range changes.SecurityChanged {
			path := canonicalIndexPath(source, raw)
			if !diskIndexPathWithin(path, mount) || ignoredIndexPath(source, path, mount) {
				continue
			}
			for _, blocked := range original.Tree.blocked {
				if !diskIndexPathWithin(blocked, path) && !diskIndexPathWithin(path, blocked) {
					continue
				}
				bKey := diskIndexPathKey(blocked)
				if bKey == mountKey {
					log.Printf("[disk index] rebuild-detail reason=blocked-mount")
					return ScanResult{}, ErrDiskIndexRebuildNeeded
				}
				if _, dup := mustSeen[bKey]; dup {
					continue
				}
				mustSeen[bKey] = struct{}{}
				mustRoots = append(mustRoots, blocked)
			}
		}
	}
	mustRoots = coalesceDiskIndexRoots(mustRoots)

	type fileChange struct {
		path        string
		size, mtime uint64
		removed     bool
		skip        bool
	}
	var roots, uncertain []string
	var files []fileChange
	var lastClassifyDir string
	var lastClassifyOK bool
	var hasLastClassifyDir bool
	classify := func(path string, out lstatOutcome) {
		switch {
		case errors.Is(out.err, os.ErrNotExist):
			files = append(files, fileChange{path: path, removed: true})
		case out.err != nil:
			uncertain = append(uncertain, path)
		case out.info.IsDir():
			roots = append(roots, path)
		default:
			dir, _ := splitCleanParentBase(path)
			ok := lastClassifyOK
			if !hasLastClassifyDir || dir != lastClassifyDir {
				_, ok = original.Tree.FindNodeByPath(dir)
				lastClassifyDir, lastClassifyOK, hasLastClassifyDir = dir, ok, true
			}
			if !ok {
				roots = append(roots, dir)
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
	// One-shot retries of still-retryable blocked directories join the rescan
	// set only while they still exist as directories — a vanished gap cannot
	// be covered by any scan result.
	for _, gap := range retry {
		gap = canonicalIndexPath(source, gap)
		if !diskIndexPathWithin(gap, mount) || ignoredIndexPath(source, gap, mount) {
			continue
		}
		info, err := os.Lstat(gap)
		if err != nil || !info.IsDir() {
			continue
		}
		roots = append(roots, gap)
	}
	roots = coalesceDiskIndexRoots(roots)
	rescanned := make(diskIndexPathSet, len(roots))
	for _, root := range roots {
		rescanned.add(root)
	}
	// NTFS directory totals can include links missing from the tree's navigable
	// paths. Reconcile deletions and subtree replacement before editing those totals.
	var removed []uint32
	var hardLinkIndices []int
	for i := range files {
		change := &files[i]
		if rescanned.contains(change.path) {
			continue
		}
		if change.removed {
			if original.Tree.ntfs {
				if idx, ok := original.Tree.FindNodeByPath(change.path); ok {
					removed = append(removed, idx)
				}
			}
			continue
		}
		if original.Tree.ntfs {
			// A file already present with the exact same name and allocated size
			// cannot alter any directory total or unique size even if hard-linked.
			if idx, ok := original.Tree.FindNodeByPath(change.path); ok &&
				!original.Tree.IsDir(idx) &&
				original.Tree.EntryName(idx) == filepath.Base(change.path) &&
				original.Tree.SizeOf(idx) == change.size {
				continue
			}
			hardLinkIndices = append(hardLinkIndices, i)
		}
	}
	if len(hardLinkIndices) > 0 {
		type hardLinkOutcome struct {
			crossDir     bool
			known        bool
			inaccessible bool
			err          error
		}
		hlOutcomes := make([]hardLinkOutcome, len(hardLinkIndices))
		workerCount := min(max(8, runtime.GOMAXPROCS(0)*2), 32, len(hardLinkIndices))
		if workerCount == 1 {
			if err := ctx.Err(); err != nil {
				return ScanResult{}, err
			}
			c, k, inacc, e := diskIndexHardLinkCheck(files[hardLinkIndices[0]].path)
			hlOutcomes[0] = hardLinkOutcome{crossDir: c, known: k, inaccessible: inacc, err: e}
		} else {
			const chunkSize = 64
			var next atomic.Int64
			var hlWG sync.WaitGroup
			for range workerCount {
				hlWG.Go(func() {
					for {
						if ctx.Err() != nil {
							return
						}
						start := int(next.Add(chunkSize) - chunkSize)
						if start >= len(hardLinkIndices) {
							return
						}
						end := min(start+chunkSize, len(hardLinkIndices))
						for pos := start; pos < end; pos++ {
							if pos&15 == 0 && ctx.Err() != nil {
								return
							}
							c, k, inacc, e := diskIndexHardLinkCheck(files[hardLinkIndices[pos]].path)
							hlOutcomes[pos] = hardLinkOutcome{crossDir: c, known: k, inaccessible: inacc, err: e}
						}
					}
				})
			}
			hlWG.Wait()
			if err := ctx.Err(); err != nil {
				return ScanResult{}, err
			}
		}
		inaccessibleCount := 0
		var sampleInaccessibleErr error
		for pos, out := range hlOutcomes {
			if out.crossDir {
				log.Printf("[disk index] rebuild-detail reason=cross-dir-hardlink checked=%d", len(hardLinkIndices))
				return ScanResult{}, ErrDiskIndexRebuildNeeded
			}
			if !out.known {
				if out.inaccessible {
					// Match Lstat permission failures: leave the existing tree
					// entry untouched and record unknown coverage rather than
					// forcing a whole-volume MFT rebuild for a locked system file.
					files[hardLinkIndices[pos]].skip = true
					uncertain = append(uncertain, files[hardLinkIndices[pos]].path)
					inaccessibleCount++
					if sampleInaccessibleErr == nil {
						sampleInaccessibleErr = out.err
					}
					continue
				}
				log.Printf("[disk index] rebuild-detail reason=hardlink-unknown checked=%d error=%v", len(hardLinkIndices), out.err)
				return ScanResult{}, ErrDiskIndexRebuildNeeded
			}
		}
		if inaccessibleCount > 0 {
			log.Printf("[disk index] hardlink check inaccessible=%d checked=%d sample_error=%v", inaccessibleCount, len(hardLinkIndices), sampleInaccessibleErr)
		}
	}
	if len(roots) == 0 && len(files) == 0 && len(uncertain) == 0 {
		return original, nil
	}
	var estimated uint64
	rootEst := make([]uint64, len(roots))
	for i, root := range roots {
		if idx, ok := original.Tree.FindNodeByPath(root); ok {
			est := original.Tree.FileCountOf(idx)
			rootEst[i] = est
			estimated = saturatingAdd(estimated, est)
		}
	}
	if len(roots) > 20_000 || (estimated > 50_000 && float64(estimated)/float64(max(uint64(1), original.Tree.FileCountOf(0))) > 0.20 && !diskIndexCoversChildren(mount, roots)) {
		log.Printf("[disk index] rebuild-detail reason=subtree-budget roots=%d estimated=%d", len(roots), estimated)
		return ScanResult{}, ErrDiskIndexRebuildNeeded
	}
	prepareDur := time.Since(prepareStarted).Round(time.Millisecond)
	type subtreeResult struct {
		scan *ScanResult
		err  error
	}
	subtreeStarted := time.Now()
	results := make([]subtreeResult, len(roots))
	// Schedule largest estimated subtrees first (LPT) so one big directory near
	// the end of a lexicographical list does not leave other workers idle.
	order := make([]int, len(roots))
	for i := range order {
		order[i] = i
	}
	if len(order) > 1 {
		sort.Slice(order, func(a, b int) bool {
			ia, ib := order[a], order[b]
			if rootEst[ia] != rootEst[ib] {
				return rootEst[ia] > rootEst[ib]
			}
			return ia < ib
		})
	}
	sizedSource, hasSized := source.(sizedSubtreeScanner)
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
					log.Printf("[disk index] rebuild-detail reason=root-not-dir")
					results[i].err = ErrDiskIndexRebuildNeeded
					continue
				}
				var scan ScanResult
				if hasSized {
					scan, err = sizedSource.ScanSubtree(ctx, VolumeFromMountPoint(roots[i]), rootEst[i], len(roots))
				} else {
					scan, err = source.Scan(ctx, VolumeFromMountPoint(roots[i]), true)
				}
				results[i] = subtreeResult{&scan, err}
			}
		})
	}
	for _, i := range order {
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
	subtreeDur := time.Since(subtreeStarted).Round(time.Millisecond)
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	denied := 0
	var deniedLogs []string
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
				deniedLogs = append(deniedLogs, fmt.Sprintf("[disk index] subtree coverage unknown: %q error=%v", roots[i], result.err))
			}
			continue
		}
		if result.err != nil {
			return ScanResult{}, result.err
		}
		if original.Tree.ntfs {
			if idx, ok := original.Tree.FindNodeByPath(roots[i]); ok {
				removed = append(removed, idx)
			}
		}
	}
	if original.Tree.pruneTouchesKnownHardLinks(removed) {
		log.Printf("[disk index] rebuild-detail reason=prune-known-hardlinks removed=%d", len(removed))
		return ScanResult{}, ErrDiskIndexRebuildNeeded
	}
	if denied > 0 {
		deniedLogs = append(deniedLogs, fmt.Sprintf("[disk index] unreadable subtrees retained=%d", denied))
		log.Print(strings.Join(deniedLogs, "\n"))
	}
	cloneStarted := time.Now()
	updated := original
	updated.Tree = original.Tree.Clone()
	cloneDur := time.Since(cloneStarted).Round(time.Millisecond)
	applyStarted := time.Now()
	previousCoverage := updated.Tree.blocked
	updated.Tree.blocked = nil
	var cleared diskIndexPathSet
	var coverageAncestors map[string]struct{}
	if len(previousCoverage) > 0 {
		coverageAncestors = make(map[string]struct{}, len(previousCoverage)*4)
		for _, cov := range previousCoverage {
			for p := diskIndexPathKey(cov); ; {
				if _, exists := coverageAncestors[p]; exists {
					break
				}
				coverageAncestors[p] = struct{}{}
				parent := diskIndexPathParent(p)
				if parent == p {
					break
				}
				p = parent
			}
		}
	}
	markCleared := func(path string) {
		if len(coverageAncestors) == 0 {
			return
		}
		key := diskIndexPathKey(path)
		if _, relevant := coverageAncestors[key]; !relevant {
			return
		}
		if cleared == nil {
			cleared = make(diskIndexPathSet)
		}
		cleared[key] = struct{}{}
	}
	var lastDir string
	var lastDirIdx uint32
	var lastDirOK bool
	var hasLastDir bool
	resolveParent := func(dir string) (uint32, bool) {
		if hasLastDir && dir == lastDir && (!lastDirOK || (updated.Tree.Valid(lastDirIdx) && updated.Tree.IsDir(lastDirIdx))) {
			return lastDirIdx, lastDirOK
		}
		idx, ok := updated.Tree.FindNodeByPath(dir)
		ok = ok && updated.Tree.IsDir(idx)
		lastDir, lastDirIdx, lastDirOK, hasLastDir = dir, idx, ok, true
		return idx, ok
	}
	for _, change := range files {
		if change.skip || rescanned.contains(change.path) {
			continue
		}
		dir, name := splitCleanParentBase(change.path)
		if change.removed {
			if parent, ok := resolveParent(dir); ok {
				if idx, found := updated.Tree.findChild(parent, name); found {
					updated.Tree.RemoveSubtreeInplace(idx)
				}
			}
			markCleared(change.path)
		} else {
			if parent, ok := resolveParent(dir); ok {
				updated.Tree.upsertFileUnderParent(parent, name, change.size, change.mtime)
			}
			markCleared(change.path)
		}
	}
	for i, root := range roots {
		if results[i].err != nil {
			continue
		}
		subtree := results[i].scan
		if subtree != nil && subtree.Tree == nil && subtree.Spill == nil {
			log.Printf("[disk index] rebuild-detail reason=empty-subtree-scan")
			return ScanResult{}, ErrDiskIndexRebuildNeeded
		}
		dir, name := splitCleanParentBase(root)
		parent, ok := updated.Tree.FindNodeByPath(dir)
		if !ok || !updated.Tree.IsDir(parent) {
			continue
		}
		markCleared(root)
		if idx, ok := updated.Tree.findChild(parent, name); ok {
			updated.Tree.RemoveSubtreeInplace(idx)
		}
		if subtree != nil {
			if subtree.Spill != nil {
				if err := updated.Tree.appendSpillSubtree(ctx, parent, name, subtree); err != nil {
					return ScanResult{}, err
				}
			} else {
				updated.Tree.AppendSubtree(parent, subtree.Tree, name)
			}
		}
	}
	// Clear only old gaps. A successfully rescanned subtree may report new
	// gaps under the same root, which must survive publication.
	if len(cleared) > 0 {
		previousCoverage = slices.DeleteFunc(previousCoverage, func(path string) bool { return cleared.contains(path) })
	}
	updated.Tree.blocked = append(previousCoverage, updated.Tree.blocked...)
	updated.Tree.blocked = append(updated.Tree.blocked, uncertain...)
	applyDur := time.Since(applyStarted).Round(time.Millisecond)
	rebuildStarted := time.Now()
	updated.Tree.RebuildChildArrays()
	refreshDiskScanTotals(&updated)
	log.Printf("[disk index] phase=subtree-scans lstat=%s subtree-scans=%s clone=%s apply=%s rebuild-arrays=%s roots=%d files=%d estimated=%d mapped=%v nodes=%d", prepareDur, subtreeDur, cloneDur, applyDur, time.Since(rebuildStarted).Round(time.Millisecond), len(roots), len(files), estimated, original.Tree.base != nil, original.Tree.nodeCount())
	return updated, nil
}

// Keys and queries are canonical absolute volume paths (case-folded on Windows).
// Walking parents preserves component boundaries without comparing every pair.
type diskIndexPathSet map[string]struct{}

func (paths diskIndexPathSet) add(path string) {
	paths[diskIndexPathKey(path)] = struct{}{}
}

func diskIndexPathParent(path string) string {
	if runtime.GOOS != "windows" && len(path) > 0 && path[0] == '/' {
		if len(path) == 1 {
			return "/"
		}
		if i := strings.LastIndexByte(path, '/'); i >= 0 {
			if i == 0 {
				return "/"
			}
			return path[:i]
		}
	}
	return filepath.Dir(path)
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
		parent := diskIndexPathParent(path)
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
	stats := scan.Tree.volumeStats()
	scan.TotalSize, scan.FileCount = stats.TotalSize, stats.FileCount
	scan.DirCount = scan.Tree.CountUsedDirs()
	scan.RecordsRead = saturatingAdd(scan.FileCount, scan.DirCount)
	scan.RecordsExpected = scan.RecordsRead
	scan.UniqueFiles, scan.UniqueSize = stats.UniqueFiles, stats.UniqueSize
}
