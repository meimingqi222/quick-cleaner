package ui

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

// fakeUpdates stands in for mygo.Updater: installs counts the calls that
// would replace the app on disk.
type fakeUpdates struct {
	enabled           bool
	mu                sync.Mutex
	version           string
	checkErr, instErr error
	checks, installs  atomic.Int32
}

func (f *fakeUpdates) Enabled() bool { return f.enabled }
func (f *fakeUpdates) Check(context.Context) (*AvailableUpdate, error) {
	f.checks.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkErr != nil || f.version == "" {
		return nil, f.checkErr
	}
	return &AvailableUpdate{Version: f.version, Notes: "notes", ReleaseURL: "https://example.test/v" + f.version, Install: func(_ context.Context, progress func(int64, int64)) error {
		f.installs.Add(1)
		progress(5, 10)
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.instErr
	}}, nil
}

func awaitUpdate(t *testing.T, c *UpdateController, done func(UpdateSnapshot) bool) UpdateSnapshot {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if s := c.Snapshot(); done(s) {
			return s
		}
		select {
		case <-c.Changes():
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			t.Fatalf("update state timed out: %+v", c.Snapshot())
		}
	}
}

func TestUpdateControllerInstallsOnlyAfterExplicitClicks(t *testing.T) {
	f := &fakeUpdates{enabled: true, version: "9.9.9"}
	c := NewUpdateController("0.0.1", UpdatePreferences{AutoCheck: true}, nil, f)
	defer c.Close()
	c.OpenDialog()
	if c.Snapshot().ShowDialog {
		t.Fatal("idle dialog opened")
	}
	c.Check(false)
	s := awaitUpdate(t, c, func(s UpdateSnapshot) bool { return !s.Checking && s.Status.Kind != core.UpdateChecking })
	// Install replaces the app's files, so a check alone must never start it.
	if s.Status.Kind != core.UpdateAvailable || s.Status.LatestVersion != "9.9.9" || s.Status.ReleaseURL == "" || f.installs.Load() != 0 || s.Preferences.LastCheckAt == nil {
		t.Fatalf("check: %+v installs=%d", s, f.installs.Load())
	}
	if c.Install(false, false) || c.Snapshot().ReadyToQuit {
		t.Fatal("relaunch before the update was installed")
	}
	c.StartDownload()
	s = awaitUpdate(t, c, func(s UpdateSnapshot) bool {
		return s.Status.Kind == core.UpdateDownloaded || s.Status.Kind == core.UpdateError
	})
	if s.Status.Kind != core.UpdateDownloaded || f.installs.Load() != 1 || s.ReadyToQuit {
		t.Fatalf("download: %+v installs=%d", s, f.installs.Load())
	}
	c.Check(true)
	if c.Snapshot().Status.Kind != core.UpdateDownloaded {
		t.Fatal("check replaced the installed update")
	}
	if !c.Install(true, false) || c.Snapshot().ReadyToQuit {
		t.Fatal("busy confirmation bypassed")
	}
	c.Install(true, true)
	if s = c.Snapshot(); s.Status.Kind != core.UpdateInstalling || !s.ReadyToQuit {
		t.Fatal(s)
	}
}

func TestUpdateControllerGatesAndSkippedRelease(t *testing.T) {
	dev := &fakeUpdates{version: "9.9.9"}
	c := NewUpdateController("0.0.1", UpdatePreferences{AutoCheck: true}, nil, dev)
	c.StartScheduler()
	c.Check(true)
	time.Sleep(50 * time.Millisecond)
	if c.Snapshot().Status.Kind != core.UpdateIdle || dev.checks.Load() != 0 {
		t.Fatal("development build checked for updates")
	}
	c.Close()

	f := &fakeUpdates{enabled: true, version: "9.9.9"}
	c = NewUpdateController("0.0.1", UpdatePreferences{}, nil, f)
	c.Check(false)
	if f.checks.Load() != 0 {
		t.Fatal("disabled auto check ran")
	}
	skipped := "v9.9.9"
	var saved []UpdatePreferences
	c = NewUpdateController("0.0.1", UpdatePreferences{SkippedVersion: &skipped}, func(p UpdatePreferences) { saved = append(saved, p) }, f)
	defer c.Close()
	c.Check(true)
	s := awaitUpdate(t, c, func(s UpdateSnapshot) bool { return !s.Checking && s.Status.Kind != core.UpdateChecking })
	if s.Status.Kind != core.UpdateNotAvailable || len(saved) == 0 {
		t.Fatal("skipped version offered", s)
	}
	*s.Preferences.SkippedVersion = "changed"
	if *c.Snapshot().Preferences.SkippedVersion != skipped {
		t.Fatal("snapshot aliases preferences")
	}
}

func TestUpdateControllerInstallFailureRetryAndSkip(t *testing.T) {
	f := &fakeUpdates{enabled: true, version: "9.9.9", instErr: errors.New("signature mismatch")}
	c := NewUpdateController("0.0.1", UpdatePreferences{}, nil, f)
	defer c.Close()
	c.Check(true)
	awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateAvailable })
	c.StartDownload()
	s := awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateError })
	if s.Status.Operation != core.UpdateDownload || s.Status.Message != "signature mismatch" || s.ReadyToQuit {
		t.Fatal("failed install", s)
	}
	f.mu.Lock()
	f.instErr = nil
	f.mu.Unlock()
	c.Retry()
	awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateAvailable })
	c.SkipVersion()
	if s = c.Snapshot(); s.Status.Kind != core.UpdateNotAvailable || s.Preferences.SkippedVersion == nil || *s.Preferences.SkippedVersion != "9.9.9" {
		t.Fatal("skip", s)
	}
	c.StartDownload()
	if f.installs.Load() != 1 {
		t.Fatal("skipped update installed")
	}
}

func TestUpdateControllerCheckFailureStaysSilentUnlessManual(t *testing.T) {
	f := &fakeUpdates{enabled: true, checkErr: errors.New("offline")}
	c := NewUpdateController("0.0.1", UpdatePreferences{AutoCheck: true}, nil, f)
	defer c.Close()
	c.Check(false)
	s := awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateError })
	if s.ManualCheckError != "" {
		t.Fatal(s)
	}
	c.Retry()
	s = awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.ManualCheckError != "" })
	if s.ManualCheckError != "offline" {
		t.Fatal(s)
	}
}

func TestUpdateRetryClearsOldManualError(t *testing.T) {
	service := &fakeUpdates{enabled: true, checkErr: errors.New("offline")}
	c := NewUpdateController("1", UpdatePreferences{}, nil, service)
	defer c.Close()
	c.Check(true)
	awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateError })
	service.mu.Lock()
	service.checkErr, service.version = nil, "2"
	service.mu.Unlock()
	c.Retry()
	got := awaitUpdate(t, c, func(s UpdateSnapshot) bool { return s.Status.Kind == core.UpdateAvailable })
	if got.ManualCheckError != "" {
		t.Fatal("successful retry still reports the earlier failure")
	}
}
