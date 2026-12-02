package ui

import (
	"context"
	"sync"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

type UpdatePreferences struct {
	AutoCheck      bool
	SkippedVersion *string
	LastCheckAt    *int64
}

type UpdateSnapshot struct {
	Status                            core.UpdateStatus
	Preferences                       UpdatePreferences
	Checking, ShowDialog, ReadyToQuit bool
	ManualCheckError                  string
}

// UpdateService is the app's updater, mygo.Updater in the product. Check
// returns nil when the app is up to date.
type UpdateService interface {
	Enabled() bool
	Check(ctx context.Context) (*AvailableUpdate, error)
}

// AvailableUpdate is a newer release. Install downloads it, checks its
// signature and replaces the app on disk; the new version runs after the
// app relaunches.
type AvailableUpdate struct {
	Version, Notes, ReleaseURL string
	Install                    func(ctx context.Context, progress func(done, total int64)) error
}

// UpdateController owns update work, not windows. The product observes Changes,
// reads Snapshot on its UI thread, and relaunches only after ReadyToQuit.
// Discovery never downloads: Install replaces the app's files, so it starts
// only from an explicit Download.
type UpdateController struct {
	mu              sync.Mutex
	state           UpdateSnapshot
	service         UpdateService
	pending         *AvailableUpdate
	persist         func(UpdatePreferences)
	ctx             context.Context
	cancel          context.CancelFunc
	changes         chan struct{}
	schedulerCancel context.CancelFunc
}

// persist runs serialized with state changes and must not call back into the
// controller. It updates only update preferences, not unrelated product settings.
func NewUpdateController(version string, prefs UpdatePreferences, persist func(UpdatePreferences), service UpdateService) *UpdateController {
	ctx, cancel := context.WithCancel(context.Background())
	return &UpdateController{
		state:   UpdateSnapshot{Status: core.UpdateStatus{Kind: core.UpdateIdle, CurrentVersion: version}, Preferences: cloneUpdatePreferences(prefs)},
		service: service, persist: persist, ctx: ctx, cancel: cancel, changes: make(chan struct{}, 1),
	}
}

func cloneUpdatePreferences(p UpdatePreferences) UpdatePreferences {
	if p.SkippedVersion != nil {
		v := *p.SkippedVersion
		p.SkippedVersion = &v
	}
	if p.LastCheckAt != nil {
		v := *p.LastCheckAt
		p.LastCheckAt = &v
	}
	return p
}

// Enabled reports whether this build can update itself: a released build
// installed where it can write.
func (c *UpdateController) Enabled() bool { return c.service.Enabled() }

func (c *UpdateController) Snapshot() UpdateSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.state
	s.Preferences = cloneUpdatePreferences(s.Preferences)
	if s.Status.Progress.Total != nil {
		v := *s.Status.Progress.Total
		s.Status.Progress.Total = &v
	}
	return s
}

func (c *UpdateController) Changes() <-chan struct{} { return c.changes }
func (c *UpdateController) notifyLocked() {
	select {
	case c.changes <- struct{}{}:
	default:
	}
}
func (c *UpdateController) saveLocked() {
	if c.persist != nil {
		c.persist(cloneUpdatePreferences(c.state.Preferences))
	}
}

func (c *UpdateController) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel()
	if c.schedulerCancel != nil {
		c.schedulerCancel()
		c.schedulerCancel = nil
	}
}

func (c *UpdateController) SetAutoCheck(enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Preferences.AutoCheck = enabled
	c.saveLocked()
	if !enabled && c.schedulerCancel != nil {
		c.schedulerCancel()
		c.schedulerCancel = nil
	}
	c.notifyLocked()
}

func (c *UpdateController) StartScheduler() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.service.Enabled() || c.ctx.Err() != nil || c.schedulerCancel != nil || !c.state.Preferences.AutoCheck {
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	c.schedulerCancel = cancel
	go func() {
		timer := time.NewTimer(time.Duration(core.FirstCheckDelayMS) * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				c.Check(false)
				timer.Reset(time.Duration(core.CheckIntervalMS) * time.Millisecond)
			}
		}
	}()
}

func (c *UpdateController) Check(manual bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || !c.service.Enabled() || (!manual && !c.state.Preferences.AutoCheck) || c.state.Checking {
		return
	}
	switch c.state.Status.Kind {
	case core.UpdateDownloading, core.UpdateDownloaded, core.UpdateInstalling:
		return
	}
	current := c.state.Status.CurrentVersion
	skipped := cloneUpdatePreferences(c.state.Preferences).SkippedVersion
	c.state.Checking = true
	c.state.ManualCheckError = ""
	c.state.Status = core.UpdateStatus{Kind: core.UpdateChecking, CurrentVersion: current}
	c.pending = nil
	c.notifyLocked()
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		up, err := c.service.Check(ctx)
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.ctx.Err() != nil {
			return
		}
		c.state.Checking = false
		now := time.Now().Unix()
		c.state.Preferences.LastCheckAt = &now
		c.saveLocked()
		if err != nil {
			if manual {
				c.state.ManualCheckError = err.Error()
			}
			c.failLocked(core.UpdateCheck, err)
			return
		}
		if up == nil || core.IsSkipped(up.Version, skipped) {
			c.state.Status = core.UpdateStatus{Kind: core.UpdateNotAvailable, CurrentVersion: current}
		} else {
			c.pending = up
			c.state.Status = core.UpdateStatus{Kind: core.UpdateAvailable, CurrentVersion: current, LatestVersion: up.Version, Notes: up.Notes, ReleaseURL: up.ReleaseURL}
		}
		c.notifyLocked()
	}()
}

func (c *UpdateController) failLocked(op core.UpdateOperation, err error) {
	c.state.Status = core.UpdateStatus{Kind: core.UpdateError, CurrentVersion: c.state.Status.CurrentVersion, Operation: op, Message: err.Error()}
	c.notifyLocked()
}

func (c *UpdateController) OpenDialog() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Status.WantsAttention() {
		c.state.ShowDialog = true
		c.notifyLocked()
	}
}

func (c *UpdateController) DismissDialog() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.ShowDialog = false
	c.notifyLocked()
}

func (c *UpdateController) SkipVersion() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.state.Status.LatestVersionValue(); v != nil {
		c.state.Preferences.SkippedVersion = v
		c.saveLocked()
	}
	c.state.ShowDialog = false
	if c.state.Status.Kind == core.UpdateAvailable {
		c.state.Status = core.UpdateStatus{Kind: core.UpdateNotAvailable, CurrentVersion: c.state.Status.CurrentVersion}
		c.pending = nil
	}
	c.notifyLocked()
}

// StartDownload downloads, verifies and installs the available update. The
// running app is untouched; the new version runs after Install relaunches.
func (c *UpdateController) StartDownload() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.state.Status.Kind != core.UpdateAvailable || c.pending == nil {
		return
	}
	up, s := c.pending, c.state.Status
	s.Kind = core.UpdateDownloading
	s.Progress = core.DownloadProgress{}
	c.state.Status = s
	c.notifyLocked()
	go func() {
		err := up.Install(c.ctx, func(done, total int64) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.ctx.Err() != nil || c.state.Status.Kind != core.UpdateDownloading {
				return
			}
			p := core.DownloadProgress{Transferred: uint64(max(done, 0))}
			if total > 0 {
				t := uint64(total)
				p.Total = &t
				p.Percent = min(float32(100), float32(done)/float32(total)*100)
			}
			c.state.Status.Progress = p
			c.notifyLocked()
		})
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.ctx.Err() != nil {
			return
		}
		if err != nil {
			c.failLocked(core.UpdateDownload, err)
			return
		}
		c.pending = nil
		c.state.Status = core.UpdateStatus{Kind: core.UpdateDownloaded, CurrentVersion: s.CurrentVersion, LatestVersion: s.LatestVersion, ReleaseURL: s.ReleaseURL}
		c.notifyLocked()
	}()
}

// Install returns true when the existing busy-work confirmation must be shown.
// Confirmation is per click, not retained after a failed install or a retry.
// The update is already on disk; Install only asks the app to relaunch.
func (c *UpdateController) Install(busy, confirmed bool) (needsConfirmation bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.state.Status.Kind != core.UpdateDownloaded {
		return false
	}
	if busy && !confirmed {
		return true
	}
	s := c.state.Status
	c.state.Status = core.UpdateStatus{Kind: core.UpdateInstalling, CurrentVersion: s.CurrentVersion, LatestVersion: s.LatestVersion}
	c.state.ReadyToQuit = true
	c.notifyLocked()
	return false
}

func (c *UpdateController) Retry() {
	c.mu.Lock()
	if c.state.Status.Kind != core.UpdateError {
		c.mu.Unlock()
		return
	}
	c.state.Status = core.UpdateStatus{Kind: core.UpdateIdle, CurrentVersion: c.state.Status.CurrentVersion}
	c.mu.Unlock()
	c.Check(true)
}
