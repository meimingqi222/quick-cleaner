package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

type installedUpdate struct{}

func (installedUpdate) Enabled() bool { return true }
func (installedUpdate) Check(context.Context) (*view.AvailableUpdate, error) {
	return &view.AvailableUpdate{Version: "9.9.9", Install: func(context.Context, func(int64, int64)) error { return nil }}, nil
}

func stageDownloadedUpdate(t *testing.T, r *Root) {
	t.Helper()
	r.updates = view.NewUpdateController(Version, view.UpdatePreferences{}, nil, installedUpdate{})
	t.Cleanup(r.updates.Close)
	await := func(kind core.UpdateStatusKind) {
		deadline := time.Now().Add(5 * time.Second)
		for r.updates.Snapshot().Status.Kind != kind {
			if time.Now().After(deadline) {
				t.Fatalf("update did not reach %v: %+v", kind, r.updates.Snapshot().Status)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	r.updates.Check(true)
	await(core.UpdateAvailable)
	r.updates.StartDownload()
	await(core.UpdateDownloaded)
	r.update = r.updates.Snapshot()
}

func TestDownloadedSidebarClickInstallsWhenIdle(t *testing.T) {
	r, _ := testRoot(t)
	stageDownloadedUpdate(t, r)
	r.onVersionClick()
	if r.confirming || r.confirmation.Open {
		t.Fatal("idle downloaded click opened a confirmation")
	}
	if s := r.updates.Snapshot(); s.Status.Kind != core.UpdateInstalling || !s.ReadyToQuit {
		t.Fatalf("idle click did not hand off the relaunch: %+v", s)
	}
}

func TestDownloadedSidebarClickConfirmsOnlyWhileATaskIsBusy(t *testing.T) {
	r, _ := testRoot(t)
	stageDownloadedUpdate(t, r)
	r.job = &work{cancel: func() {}}
	r.onVersionClick()
	if !r.confirming || !r.confirmation.Open || r.confirmation.Kind != view.ConfirmInstallUpdate {
		t.Fatalf("busy click did not confirm: %+v", r.confirmation)
	}
	if r.updates.Snapshot().Status.Kind != core.UpdateDownloaded {
		t.Fatal("busy click installed before confirmation")
	}
	firstID := r.confirmation.ID
	r.resolveConfirmation(firstID, false)
	if r.confirming || r.updates.Snapshot().Status.Kind != core.UpdateDownloaded {
		t.Fatal("declining the busy confirmation installed the update")
	}
	r.onVersionClick()
	if !r.confirming {
		t.Fatal("second busy click did not confirm")
	}
	r.resolveConfirmation(firstID, true)
	if !r.confirming || r.updates.Snapshot().Status.Kind != core.UpdateDownloaded {
		t.Fatal("stale acceptance from first confirmation installed the update")
	}
	r.resolveConfirmation(r.confirmation.ID, true)
	if s := r.updates.Snapshot(); s.Status.Kind != core.UpdateInstalling || !s.ReadyToQuit {
		t.Fatalf("accepted busy click did not hand off the relaunch: %+v", s)
	}
}

// mygo build stamps update manifests with mygo.json's version while the app
// compares against Version; a mismatch makes every release look new forever
// or never.
func TestMygoConfigVersionMatchesProductVersion(t *testing.T) {
	data, err := os.ReadFile("../../mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Version string }
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Version != Version {
		t.Fatalf("mygo.json version %q != internal/app Version %q", cfg.Version, Version)
	}
}

func TestUpdateProgressDoesNotResaveSettings(t *testing.T) {
	r, _ := testRoot(t)
	saves := 0
	r.save = func(core.Settings) { saves++ }
	p := view.UpdatePreferences{LastCheckAt: new(int64(10)), SkippedVersion: new("2.0")}
	r.applyUpdatePreferences(p)
	p.LastCheckAt, p.SkippedVersion = new(int64(10)), new("2.0")
	r.applyUpdatePreferences(p)
	if saves != 1 {
		t.Fatalf("identical preference values saved %d times", saves)
	}
	p.LastCheckAt = new(int64(11))
	r.applyUpdatePreferences(p)
	if saves != 2 {
		t.Fatal("new check time was not saved")
	}
}
