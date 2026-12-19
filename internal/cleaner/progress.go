package cleaner

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
)

type Disposal string

const (
	Permanent  Disposal = "permanent"
	RecycleBin Disposal = "recycle_bin"
)

type CleanResult uint8

const (
	CleanOK CleanResult = iota
	CleanSkipped
	CleanFailed
	CleanManualAction
)

type FailReason string

const (
	FailInUse              FailReason = "in_use"
	FailAccessDenied       FailReason = "access_denied"
	FailUnverified         FailReason = "unverified"
	FailChanged            FailReason = "changed"
	FailWorktreeDirty      FailReason = "worktree_dirty"
	FailWorktreeLocked     FailReason = "worktree_locked"
	FailWorktreeUnverified FailReason = "worktree_unverified"
	FailWorktreeManaged    FailReason = "worktree_managed"
	FailOther              FailReason = "other"
)

func (r FailReason) IsSkipped() bool { return r == FailInUse || r == FailUnverified }
func (r FailReason) isSkipped() bool { return r.IsSkipped() }

// CleanFailure distinguishes real filesystem paths from opaque native resource IDs.
type CleanFailure struct {
	Path string
	ID   string
}

func (f CleanFailure) Label() string {
	if f.Path != "" {
		return f.Path
	}
	return f.ID
}

type CleanSnapshot struct {
	TotalFiles, TotalBytes, Files, Bytes, Failed, Ignored uint64
	Cancelled                                             bool
	Current                                               string
}

func (s CleanSnapshot) Ratio() float64 {
	if s.TotalFiles > 0 {
		return min(1, float64(s.Files)/float64(s.TotalFiles))
	}
	if s.TotalBytes > 0 {
		return min(1, float64(s.Bytes)/float64(s.TotalBytes))
	}
	return 0
}

type CleanProgress struct {
	updateOnce                                            sync.Once
	updateIdle                                            bool
	counts                                                map[FailReason]uint64
	protected, recent, budget                             atomic.Uint64
	TotalFiles, TotalBytes, Files, Bytes, Failed, Ignored atomic.Uint64
	cancel                                                atomic.Bool
	mu                                                    sync.Mutex
	current                                               string
	reasons                                               map[string]FailReason
	workersOnce                                           sync.Once
	workers                                               chan struct{}
}

func NewCleanProgress(files, bytes uint64) *CleanProgress {
	p := &CleanProgress{}
	p.TotalFiles.Store(files)
	p.TotalBytes.Store(bytes)
	return p
}

func (p *CleanProgress) RequestCancel()  { p.cancel.Store(true) }
func (p *CleanProgress) Cancelled() bool { return p.cancel.Load() }
func (p *CleanProgress) Note(path string) {
	if p.mu.TryLock() {
		p.current = path
		p.mu.Unlock()
	}
}
func (p *CleanProgress) Snapshot() CleanSnapshot {
	p.mu.Lock()
	current := p.current
	p.mu.Unlock()
	return CleanSnapshot{TotalFiles: p.TotalFiles.Load(), TotalBytes: p.TotalBytes.Load(), Files: p.Files.Load(), Bytes: p.Bytes.Load(), Failed: p.Failed.Load(), Ignored: p.Ignored.Load(), Cancelled: p.Cancelled(), Current: current}
}

func (p *CleanProgress) Fail(path string, reason FailReason) CleanResult {
	return p.fail(path, reason)
}

func (p *CleanProgress) fail(path string, reason FailReason) CleanResult {
	p.mu.Lock()
	if p.reasons == nil {
		p.reasons = make(map[string]FailReason)
	}
	p.reasons[path] = reason
	if p.counts == nil {
		p.counts = make(map[FailReason]uint64)
	}
	p.counts[reason]++
	p.mu.Unlock()
	p.Failed.Add(1)
	// In-use and unverifiable targets were never deleted, so the docked bar
	// reports them as skipped instead of failed.
	if reason.IsSkipped() {
		p.Ignored.Add(1)
	}
	return CleanFailed
}

// FailParent records a directory left behind only because of its children.
// The leaves were already counted; counting the ancestors again would turn
// one locked file into several failures. A single real error among the
// children makes the directory a real failure; otherwise it stays a skip.
func (p *CleanProgress) FailParent(path string, children []string) CleanResult {
	return p.failParent(path, children)
}

func (p *CleanProgress) failParent(path string, children []string) CleanResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reasons == nil {
		p.reasons = make(map[string]FailReason)
	}
	reason := FailUnverified
	for _, child := range children {
		r, ok := p.reasons[child]
		if !ok || !r.IsSkipped() {
			reason = FailOther
			break
		}
		if r == FailInUse {
			reason = FailInUse
		}
	}
	p.reasons[path] = reason
	return CleanFailed
}

func (p *CleanProgress) SetReason(path string, reason FailReason) {
	p.mu.Lock()
	if p.reasons == nil {
		p.reasons = make(map[string]FailReason)
	}
	p.reasons[path] = reason
	p.mu.Unlock()
}

func (p *CleanProgress) Reason(path string) (FailReason, bool) {
	p.mu.Lock()
	r, ok := p.reasons[path]
	p.mu.Unlock()
	return r, ok
}

func (p *CleanProgress) Reasons() map[string]FailReason {
	p.mu.Lock()
	out := make(map[string]FailReason, len(p.reasons))
	for path, reason := range p.reasons {
		out[path] = reason
	}
	p.mu.Unlock()
	return out
}

// CleanParallel bounds Windows leaf-deletion fan-out across the entire recursive
// cleanup. Inline fallback avoids waiting for slots held by ancestors; all
// children finish before rmdir.
func (p *CleanProgress) CleanParallel(n int, run func(int)) {
	if runtime.GOOS != "windows" || n < 2 {
		for i := 0; i < n; i++ {
			run(i)
		}
		return
	}
	p.workersOnce.Do(func() { p.workers = make(chan struct{}, 7) })
	var pending sync.WaitGroup
	for i := 0; i < n; i++ {
		select {
		case p.workers <- struct{}{}:
			pending.Add(1)
			go func() {
				defer pending.Done()
				defer func() { <-p.workers }()
				run(i)
			}()
		default:
			run(i)
		}
	}
	pending.Wait()
}

// SplitFailures preserves internal failure evidence while presenting ordinary
// in-use/unverified skips separately. Classify leaves, never a target majority.
func (p *CleanProgress) SplitFailures(failures []CleanFailure) (failed, skipped []CleanFailure) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, failure := range failures {
		if failure.Path != "" && p.reasons[failure.Path].IsSkipped() {
			skipped = append(skipped, failure)
		} else {
			failed = append(failed, failure)
		}
	}
	return failed, skipped
}

type TargetFailInfo struct {
	Path string
	// SkippedLeaves is the in-use/unverified subset of FailedLeaves.
	FailedLeaves, SkippedLeaves uint
	Reason                      FailReason
}

type RemainingLive struct {
	Path             string
	Bytes, FileCount uint64
}

// Only direct failures contribute. Parent propagation never adds leaves.
// A probe overrun can still lead to a verified recycle, so report it separately.
func (p *CleanProgress) ReasonSummary() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("Unverified=%d InUse=%d Changed=%d Protected=%d Recent=%d AccessDenied=%d BudgetExceeded=%d", p.counts[FailUnverified], p.counts[FailInUse], p.counts[FailChanged], p.protected.Load(), p.recent.Load(), p.counts[FailAccessDenied], p.budget.Load())
}
func (p *CleanProgress) ProtectedSkip() CleanResult { p.protected.Add(1); return CleanSkipped }
func (p *CleanProgress) NoteBudgetExceeded()        { p.budget.Add(1) }
