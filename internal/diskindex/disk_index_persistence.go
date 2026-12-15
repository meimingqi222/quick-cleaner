package diskindex

import (
	"context"
	"errors"
	"log"
	"math"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
	"weak"
)

type indexSaveRequest struct {
	scan        *ScanResult
	watermark   IndexWatermark
	sequence    uint64
	incremental bool
}

type indexPersistence struct {
	sync.Mutex
	pending           *indexSaveRequest
	running           bool
	queued, completed uint64
	changed           chan struct{}
	err               error
	original, rebound *ScanResult
	watermark         IndexWatermark
}

func (m *DiskIndex) queuePersistence(v *volumeIndex, scan *ScanResult, wm IndexWatermark, incremental bool) {
	p := &v.persist
	p.Lock()
	defer p.Unlock()
	p.queued++
	// Each snapshot contains the cumulative edits from its base. Keep only
	// the newest pending snapshot while a single writer publishes in order.
	p.pending = &indexSaveRequest{scan: scan, watermark: wm, sequence: p.queued, incremental: incremental}
	if !p.running {
		p.running = true
		go m.persistSnapshots(v)
	}
}

func (m *DiskIndex) persistSnapshots(v *volumeIndex) {
	p := &v.persist
	for {
		p.Lock()
		r := p.pending
		p.pending = nil
		if r == nil {
			p.running = false
			p.Unlock()
			return
		}
		p.Unlock()
		started := time.Now()
		save := func(scan *ScanResult) (DiskIndexSaveResult, error) {
			if r.incremental {
				return m.writer.PersistIncrementalWatermark(scan.Volume, scan.Tree, r.watermark)
			}
			return m.writer.SaveWatermark(scan.Volume, scan.Tree, r.watermark)
		}
		result, err := save(r.scan)
		log.Printf("[disk index] phase=background-persist duration=%s incremental=%v delta=%v compacted=%v watermark=%+v error=%v", time.Since(started).Round(time.Millisecond), r.incremental, result.Delta, result.Compacted, r.watermark, err)
		// A failed checkpoint leaves the watermark behind, and every later
		// launch replays a longer history until it ends in a volume rebuild.
		if errors.Is(err, ErrDiskIndexCorrupt) {
			if repaired, fixed := r.scan.Tree.quarantineUnrepresentable(); fixed > 0 {
				scan := *r.scan
				scan.Tree = repaired
				started = time.Now()
				result, err = save(&scan)
				log.Printf("[disk index] phase=background-persist-quarantine nodes=%d duration=%s compacted=%v error=%v", fixed, time.Since(started).Round(time.Millisecond), result.Compacted, err)
			}
		}
		var rebound *ScanResult
		if err == nil && (result.Compacted || !r.incremental) {
			// New base IDs must be adopted together with their mapping. Never
			// change an already-published snapshot or rebind a newer scan.
			started = time.Now()
			loaded, loadErr := m.writer.Load(r.scan.Volume)
			log.Printf("[disk index] phase=background-rebind duration=%s error=%v", time.Since(started).Round(time.Millisecond), loadErr)
			if loadErr == nil && loaded.Scan.Tree != nil && loaded.Watermark() == r.watermark {
				loaded.Scan.Tree.reboundFrom = weak.Make(r.scan.Tree)
				loaded.Scan.ElapsedMS = r.scan.ElapsedMS
				loaded.Scan.Incomplete = r.scan.Incomplete
				loaded.Scan.Stale = r.scan.Stale
				rebound = &loaded.Scan
			}
		}
		if err == nil && (!r.incremental || result.Compacted) {
			if _, pruneErr := m.cache.PruneOrphansKeeping(m.knownVolumes(r.scan.Volume)...); pruneErr != nil {
				log.Printf("[disk index] retired cache pruning: %v", pruneErr)
			}
		}
		p.Lock()
		p.completed, p.err = r.sequence, err
		if rebound != nil {
			p.original, p.rebound, p.watermark = r.scan, rebound, r.watermark
		} else {
			p.original, p.rebound = nil, nil
		}
		close(p.changed)
		p.changed = make(chan struct{})
		p.Unlock()
		if rebound != nil {
			m.tryAdoptPersisted(v)
		}
		if err == nil && (!r.incremental || result.Compacted) {
			releaseMemoryToOS()
		}
	}
}

type adoptedRebind struct {
	volume  VolumeID
	oldTree *SizeTree
	newTree *SizeTree
}

// tryAdoptPersisted opportunistically swaps v.cached to a freshly rebound
// mapped base right after background persistence finishes so heap-resident
// full-scan trees can be reclaimed immediately instead of waiting for the next
// Load or 15-minute Advance tick.
func (m *DiskIndex) tryAdoptPersisted(v *volumeIndex) {
	select {
	case v.gate <- struct{}{}:
	default:
		return
	}
	// Release v.gate before firing onRebind so listeners waking on the hook
	// can Peek the newly adopted mapped snapshot immediately.
	ev, changed := m.swapAdoptedPersisted(v)
	<-v.gate
	if changed {
		m.notifyAdoptedRebind(ev)
	}
}

// adoptPersisted is called only with the volume gate held. A completed older
// save cannot replace newer in-memory edits or move the event watermark back.
func (m *DiskIndex) adoptPersisted(v *volumeIndex) {
	if ev, changed := m.swapAdoptedPersisted(v); changed {
		m.notifyAdoptedRebind(ev)
	}
}

func (m *DiskIndex) swapAdoptedPersisted(v *volumeIndex) (adoptedRebind, bool) {
	var ev adoptedRebind
	p := &v.persist
	p.Lock()
	if p.rebound != nil && v.cached == p.original && v.watermark == p.watermark {
		if p.original != nil {
			ev.oldTree = p.original.Tree
		}
		ev.newTree = p.rebound.Tree
		ev.volume = v.volume
		v.cached = p.rebound
	}
	// The volume gate excludes a pending assignment to v.cached. A mismatch
	// here means these completed snapshots have already been superseded.
	p.original, p.rebound = nil, nil
	p.Unlock()
	return ev, ev.oldTree != nil && ev.newTree != nil && ev.oldTree != ev.newTree
}

func (m *DiskIndex) notifyAdoptedRebind(ev adoptedRebind) {
	m.rebindMu.Lock()
	hook := m.onRebind
	m.rebindMu.Unlock()
	if hook != nil {
		go hook(ev.volume, ev.oldTree, ev.newTree)
	}
	if !ev.oldTree.IsMapped() && ev.newTree.IsMapped() {
		releaseMemoryToOS()
	}
}

// Flush waits for writes queued before this call across all loaded volumes,
// including base validation. Close stays nonblocking; callers that need durable
// completion must Flush.
func (m *DiskIndex) Flush(ctx context.Context) error {
	entries := m.snapshotVolumeEntries()
	var errs []error
	for _, v := range entries {
		p := &v.persist
		p.Lock()
		target := p.queued
		for p.completed < target {
			changed := p.changed
			p.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
			}
			p.Lock()
		}
		err := p.err
		p.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		select {
		case v.gate <- struct{}{}:
			m.adoptPersisted(v)
			<-v.gate
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.Join(errs...)
}

// quarantineUnrepresentable returns a private copy the v7 writer can encode;
// the published snapshot stays untouched for concurrent readers. Times and
// counts saturate as acquisition does. A node whose name cannot be encoded is
// dropped and its parent marked uncovered, so discovery rescans it live
// instead of reading the gap as absence. Base nodes were validated at load.
func (t *SizeTree) quarantineUnrepresentable() (*SizeTree, int) {
	out := t.Clone()
	candidates := make([]uint32, 0, len(out.overrides)+len(out.entries))
	for idx := range out.overrides {
		candidates = append(candidates, idx)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })
	for idx := out.baseCount; idx < out.nodeCount(); idx++ {
		candidates = append(candidates, uint32(idx))
	}
	fixed := 0
	for _, idx := range candidates {
		e := out.slot(idx)
		if e.Mtime > math.MaxUint32 || e.files > math.MaxUint32 {
			e.Mtime, e.files = min(e.Mtime, math.MaxUint32), min(e.files, math.MaxUint32)
			out.setSlot(idx, e)
			fixed++
		}
		if idx == 0 || int(idx) < out.baseCount || (len(e.Name) <= math.MaxUint16 && utf8.ValidString(e.Name) && validDiskIndexName(e.Name)) {
			continue
		}
		if e.Used {
			if parent := out.PathOf(e.Parent); parent != "" {
				out.blocked = append(out.blocked, parent)
			}
			out.RemoveSubtreeInplace(idx)
		}
		// Appended tombstones are still encoded; only their name must be valid.
		e = out.slot(idx)
		e.Name = "_"
		out.setSlot(idx, e)
		fixed++
	}
	return out, fixed
}
