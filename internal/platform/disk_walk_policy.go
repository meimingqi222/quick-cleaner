package platform

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const diskWalkMirror = "/System/Volumes/Data"

// diskWalkSkipDir excludes other APFS roles and the /Volumes mount folder from this volume's tree.
func diskWalkSkipDir(path string) bool {
	if diskWalkPseudoRoots[path] || path == "/Volumes" {
		return true
	}
	return path == "/System/Volumes" || strings.HasPrefix(path, "/System/Volumes/")
}

func diskWalkMountedRole(name string) bool {
	switch name {
	case "Preboot", "VM", "Update", "Recovery", "iSCPreboot", "Hardware", "xART":
		return true
	default:
		return false
	}
}

// DiskWalkIgnoredPath reports paths that must not enter this volume's index on
// a full walk or an incremental refresh. mount is the volume being indexed:
// walking / must not ingest /Volumes/*, but an external disk mounted there
// still indexes its own contents.
func DiskWalkIgnoredPath(path, mount string) bool {
	if diskWalkSkipDir(path) {
		return true
	}
	for root := range diskWalkPseudoRoots {
		if strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	if strings.HasPrefix(path, "/System/Volumes/") {
		return true
	}
	if (mount == "/" || mount == "") && strings.HasPrefix(path, "/Volumes/") {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/Volumes/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		return diskWalkMountedRole(name)
	}
	return false
}

// Pseudo-filesystem roots are skipped on a root-volume walk: devfs/autofs
// nodes hold no disk blocks and enumerate kernel objects, not user data.
var diskWalkPseudoRoots = map[string]bool{
	"/dev":       true,
	"/net":       true,
	"/home":      true,
	"/automount": true,
	"/Network":   true,
}

type diskWalkBatch struct {
	items    []diskWalkItem
	reason   MacWalkCoverageReason
	err      error
	fallback bool
}
type diskWalkEnumerate func(context.Context, string, time.Duration) diskWalkBatch
type diskWalkEnumerateTask func(context.Context, string, time.Duration, bool) diskWalkBatch
type diskWalkState struct {
	slots chan struct{}
	hung  sync.Map
}

// diskWalkDirRef is a directory entry as the worker prepared it: pos is its
// index inside the batch (the coordinator turns it into the global index) and
// reason marks children that are recorded but never queued.
type diskWalkDirRef struct {
	pos    int
	path   string
	reason MacWalkCoverageReason
}

// diskWalkPrepared is a worker-finished batch: entries carry the final Parent,
// counts are pre-aggregated, and every string operation already ran on the
// worker. The coordinator only assigns indexes and appends.
type diskWalkPrepared struct {
	entries    []MacWalkEntry
	subdirs    []diskWalkDirRef // reason == "" means queue for enumeration
	parentMeta bool             // a file had missing/errored attributes
	dirs       uint64
	files      uint64
	others     uint64
	allocated  uint64
	mirrors    uint64
	reason     MacWalkCoverageReason
	err        error
	fallback   bool
}

// diskWalkJoinPath joins a validated name under an absolute directory. It
// skips filepath.Clean: names cannot contain "/" and dir never ends in one
// except the root itself.
func diskWalkJoinPath(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// diskWalkPrepare mirrors Rust's prepare_batch: filter the data-volume mirror,
// classify each entry, aggregate counters, join subdirectory paths. Everything
// per-entry runs on the worker so the coordinator's hot loop stays a memcpy.
func diskWalkPrepare(dir string, parent uint64, batch diskWalkBatch) diskWalkPrepared {
	p := diskWalkPrepared{reason: batch.reason, err: batch.err, fallback: batch.fallback}
	p.entries = make([]MacWalkEntry, 0, len(batch.items))
	for _, item := range batch.items {
		e := item.MacWalkEntry
		e.Parent = parent
		e.Used = true
		if e.IsDir {
			path := diskWalkJoinPath(dir, e.Name)
			if diskWalkSkipDir(path) {
				p.mirrors++
				continue
			}
			e.Size = 0
			p.dirs++
			pos := len(p.entries)
			switch {
			case e.AttributeError != 0 || !item.flagsKnown:
				p.subdirs = append(p.subdirs, diskWalkDirRef{pos: pos, path: path, reason: MacWalkMetadata})
			case e.Flags&diskWalkDataless != 0:
				p.subdirs = append(p.subdirs, diskWalkDirRef{pos: pos, path: path, reason: MacWalkDataless})
			default:
				p.subdirs = append(p.subdirs, diskWalkDirRef{pos: pos, path: path})
			}
		} else if e.IsRegular {
			p.files++
			p.allocated += e.Size
			if e.AttributeError != 0 || !e.SizeKnown {
				p.parentMeta = true
			}
		} else {
			p.others++
			if e.AttributeError != 0 {
				p.parentMeta = true
			}
		}
		p.entries = append(p.entries, e)
	}
	return p
}

const diskWalkMaxConcurrency = 16

var diskWalkProcess = diskWalkState{slots: make(chan struct{}, diskWalkMaxConcurrency)}

type diskWalkJob struct {
	ctx           context.Context
	path          string
	id            uint64
	parent        uint64
	flagsVerified bool
	soft          time.Duration
}

type diskWalkWorker struct {
	jobs      chan diskWalkJob
	abandoned atomic.Bool
}

type diskWalkTask struct {
	path          string
	index         uint64
	flagsVerified bool
	started       time.Time
	worker        *diskWalkWorker
}
type diskWalkCompletion struct {
	id       uint64
	prepared diskWalkPrepared
	worker   *diskWalkWorker
}

func diskWalkAcquire(ctx context.Context, volume VolumeID, progress func(MacWalkProgress), enum diskWalkEnumerate, state *diskWalkState, workers int, soft, hard time.Duration) (MacWalkResult, error) {
	return diskWalkAcquireTasks(ctx, volume, progress, func(ctx context.Context, path string, budget time.Duration, _ bool) diskWalkBatch {
		return enum(ctx, path, budget)
	}, state, workers, soft, hard)
}

// Hung native calls keep their process-wide slot until they actually return.
// Unlike unbounded replacement threads, abandoning a timeout cannot exceed the
// process-wide slot cap of simultaneous kernel enumerations, including across
// scans and cancellations.
func diskWalkAcquireTasks(ctx context.Context, volume VolumeID, progress func(MacWalkProgress), enum diskWalkEnumerateTask, state *diskWalkState, workers int, soft, hard time.Duration) (MacWalkResult, error) {
	r := MacWalkResult{Volume: volume, RootIndex: MacWalkRootIndex}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	root := filepath.Clean(volume.MountPoint())
	r.Entries = []MacWalkEntry{{Name: volume.Display(), IsDir: true, Used: true}}
	r.Counts.Entries = 1
	r.Counts.Directories = 1
	spill := &macWalkSpill{}
	queue := []diskWalkTask{{path: root, index: 0, flagsVerified: false}}
	qHead := 0
	active := map[uint64]diskWalkTask{}
	var sequence uint64
	maxSlots := max(1, cap(state.slots))
	workers = max(1, min(maxSlots, workers))
	done := make(chan diskWalkCompletion, maxSlots+workers)
	idle := make([]*diskWalkWorker, 0, workers)
	covered := map[uint64]bool{}
	addCoverage := func(task diskWalkTask, reason MacWalkCoverageReason, err error) {
		if covered[task.index] {
			return
		}
		covered[task.index] = true
		r.Incomplete = append(r.Incomplete, MacWalkCoverage{task.index, task.path, reason, err})
		r.Counts.IncompleteDirectories++
		switch reason {
		case MacWalkDataless:
			r.Counts.SkippedDataless++
		case MacWalkHung:
			r.Counts.SkippedHung++
		case MacWalkTimeout:
			r.Counts.TimedOutDirectories++
		}
	}
	notify := func() {
		if progress != nil {
			progress(r.Counts)
		}
	}
	popQueue := func() diskWalkTask {
		task := queue[qHead]
		queue[qHead] = diskWalkTask{}
		qHead++
		if qHead >= 4096 && qHead*2 >= len(queue) {
			n := copy(queue, queue[qHead:])
			clear(queue[n:])
			queue = queue[:n]
			qHead = 0
		}
		return task
	}
	tick := time.NewTicker(min(50*time.Millisecond, max(time.Millisecond, hard/4)))
	defer tick.Stop()
	defer func() {
		for _, w := range idle {
			close(w.jobs)
		}
		for _, task := range active {
			if task.worker != nil {
				task.worker.abandoned.Store(true)
				close(task.worker.jobs)
			}
		}
		// A scan that returns early must not leave its spill behind. A finished
		// spill is detached below, so this only catches cancellation and failure.
		spill.remove()
	}()
	for qHead < len(queue) || len(active) > 0 {
		if err := ctx.Err(); err != nil {
			for _, task := range active {
				addCoverage(task, MacWalkCancelled, err)
			}
			for i := qHead; i < len(queue); i++ {
				addCoverage(queue[i], MacWalkCancelled, err)
			}
			notify()
			return r, err
		}
		jammed := false
	dispatch:
		for qHead < len(queue) && len(active) < workers {
			task := queue[qHead]
			if _, hung := state.hung.Load(task.path); hung {
				popQueue()
				addCoverage(task, MacWalkHung, nil)
				continue
			}
			if jammed {
				popQueue()
				addCoverage(task, MacWalkCapacity, nil)
				continue
			}
			select {
			case state.slots <- struct{}{}:
			default:
				if len(active) > 0 {
					break dispatch
				}
				// With no local active task, sibling scans may hold every
				// enumeration slot. Wait for one (bounded by hard); dropping
				// the directory outright would undercount a healthy subtree.
				// Only a hung enumeration — one that never returns its slot —
				// can starve us past the timeout into a coverage gap. The jam
				// flag makes a real hang cost one timeout, not one per queued
				// directory; any successful acquire clears it since slots are
				// demonstrably cycling again.
				timer := time.NewTimer(hard)
				select {
				case state.slots <- struct{}{}:
					timer.Stop()
				case <-ctx.Done():
					timer.Stop()
					break dispatch
				case <-timer.C:
					jammed = true
					popQueue()
					addCoverage(task, MacWalkCapacity, nil)
					continue
				}
			}
			jammed = false
			popQueue()
			sequence++
			id := sequence
			var w *diskWalkWorker
			if n := len(idle); n > 0 {
				w = idle[n-1]
				idle = idle[:n-1]
			} else {
				w = &diskWalkWorker{jobs: make(chan diskWalkJob, 1)}
				go func(w *diskWalkWorker) {
					for job := range w.jobs {
						batch := enum(job.ctx, job.path, job.soft, job.flagsVerified)
						// Release the enumeration slot before preparing so a hung or
						// slow prepare cannot hold back kernel enumerations elsewhere.
						<-state.slots
						if w.abandoned.Load() {
							return
						}
						prepared := diskWalkPrepare(job.path, job.parent, batch)
						if w.abandoned.Load() {
							return
						}
						select {
						case done <- diskWalkCompletion{id: job.id, prepared: prepared, worker: w}:
						case <-job.ctx.Done():
							return
						}
					}
				}(w)
			}
			task.started = time.Now()
			task.worker = w
			active[id] = task
			w.jobs <- diskWalkJob{ctx: ctx, path: task.path, id: id, parent: task.index, flagsVerified: task.flagsVerified, soft: soft}
		}
		if len(active) == 0 {
			continue
		}
		select {
		case <-ctx.Done():
			continue
		case <-tick.C:
			for id, task := range active {
				if time.Since(task.started) >= hard {
					if task.worker != nil {
						task.worker.abandoned.Store(true)
						close(task.worker.jobs)
					}
					state.hung.Store(task.path, true)
					addCoverage(task, MacWalkTimeout, context.DeadlineExceeded)
					delete(active, id)
				}
			}
			notify()
		case completed := <-done:
			task, ok := active[completed.id]
			if !ok {
				if completed.worker != nil && !completed.worker.abandoned.Load() {
					completed.worker.abandoned.Store(true)
					close(completed.worker.jobs)
				}
				continue
			}
			delete(active, completed.id)
			if completed.worker != nil {
				idle = append(idle, completed.worker)
			}
			batch := completed.prepared
			if batch.fallback {
				r.Counts.FallbackDirectories++
			}
			if batch.reason != "" {
				addCoverage(task, batch.reason, batch.err)
			}
			if err := ctx.Err(); err != nil {
				addCoverage(task, MacWalkCancelled, err)
				continue
			}
			r.Counts.Directories += batch.dirs
			r.Counts.Files += batch.files
			r.Counts.OtherEntries += batch.others
			r.Counts.AllocatedBytes += batch.allocated
			r.Counts.ExcludedMirrors += batch.mirrors
			if batch.parentMeta {
				addCoverage(task, MacWalkMetadata, nil)
			}
			base := r.Counts.Entries
			if err := spill.keepAll(batch.entries, &r); err != nil {
				addCoverage(task, MacWalkUnreadable, err)
				notify()
				return r, err
			}
			r.Counts.Entries += uint64(len(batch.entries))
			for _, sub := range batch.subdirs {
				child := diskWalkTask{path: sub.path, index: base + uint64(sub.pos), flagsVerified: true}
				if sub.reason != "" {
					addCoverage(child, sub.reason, nil)
				} else {
					queue = append(queue, child)
				}
			}
			notify()
		}
	}
	notify()
	if spill.file != nil {
		if err := spill.finish(); err != nil {
			return r, err
		}
		// Detach before the deferred cleanup, which removes an unfinished spill.
		r.Spill = &MacWalkSpill{inner: *spill}
		*spill = macWalkSpill{}
	}
	return r, ctx.Err()
}

// keepAll appends a prepared batch, spilling the whole scan once it crosses
// the Rust threshold. The root stays in memory because coverage indexes point
// at it.
func (s *macWalkSpill) keepAll(entries []MacWalkEntry, r *MacWalkResult) error {
	if s.file == nil && int(r.Counts.Entries)+len(entries) > macWalkSpillThreshold {
		if err := s.create(); err != nil {
			// Rust keeps the memory path when the spill file cannot be created.
			r.Entries = append(r.Entries, entries...)
			return nil
		}
		for _, kept := range r.Entries[1:] {
			if err := s.appendEntry(kept); err != nil {
				s.failed = true
				return err
			}
		}
		r.Entries = r.Entries[:1]
	}
	if s.file != nil {
		for i := range entries {
			if err := s.appendEntry(entries[i]); err != nil {
				s.failed = true
				return err
			}
		}
		return nil
	}
	r.Entries = append(r.Entries, entries...)
	return nil
}

func diskWalkWorkers() int { return max(1, min(diskWalkMaxConcurrency, runtime.NumCPU()*2)) }
