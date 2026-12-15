package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func TestCancelAfterReadCompletesRejectsQueuedSnapshot(t *testing.T) {
	r, q := testRoot(t)
	r.junk.Discovering = true
	r.start(false, nil, func(context.Context) func() { return func() { t.Error("canceled snapshot published") } })
	var publication func()
	select {
	case publication = <-q:
	case <-time.After(5 * time.Second):
		t.Fatal("missing completion")
	}
	r.Cancel()
	publication()
	if r.job != nil || r.junk.Discovering {
		t.Fatal("canceled read left product busy")
	}
}

type volumesDiskOwner struct {
	calls []string
	trees map[string]*diskindex.SizeTree
}

func (f *volumesDiskOwner) Close() {}
func (f *volumesDiskOwner) Load(_ context.Context, v diskindex.VolumeID) (*diskindex.ScanResult, error) {
	f.calls = append(f.calls, v.Mount)
	return &diskindex.ScanResult{Tree: f.trees[v.Mount]}, nil
}

func TestUnelevatedSearchWithoutAnIndexAsksForAdmin(t *testing.T) {
	if runtime.GOOS != "windows" || platform.IsElevated() {
		t.Skip()
	}
	r, q := testRoot(t)
	if r.diskOwner == nil {
		t.Fatal("expected Windows disk index owner")
	}
	r.disk.Volumes = []view.DiskPageVolume{{ID: diskindex.VolumeFromMountPoint(`C:\`)}}
	r.scanSearch(false)
	dispatchNext(t, q)
	if r.job != nil || r.search.Indexing || r.search.Ready || r.search.Stale || !strings.Contains(r.dashboard.StatusText, "$MFT") {
		t.Fatalf("status %q job=%v indexing=%v ready=%v stale=%v", r.dashboard.StatusText, r.job != nil, r.search.Indexing, r.search.Ready, r.search.Stale)
	}
	select {
	case fn := <-q:
		t.Fatalf("unelevated search published unexpected extra work: %T", fn)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSearchIndexesMissingVolumesWithoutChangingDiskNavigation(t *testing.T) {
	r, q := testRoot(t)
	owner := &volumesDiskOwner{trees: map[string]*diskindex.SizeTree{}}
	for i := 0; i < 2; i++ {
		dir := t.TempDir()
		v := diskindex.VolumeFromMountPoint(dir)
		r.disk.Volumes = append(r.disk.Volumes, view.DiskPageVolume{ID: v})
		owner.trees[v.Mount] = diskindex.SizeTreeFromSnapshot(v, []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}, {Path: filepath.Join(dir, "needle.txt"), Size: 1}})
	}
	r.diskOwner = owner
	r.disk.Volume = r.disk.Volumes[0].ID
	r.tree = owner.trees[r.disk.Volume.Mount]
	r.searchTrees[r.disk.Volume.Mount] = r.tree
	diskTree := r.tree
	r.search.Query = "needle"
	r.scanSearch(false)
	dispatchNext(t, q)
	dispatchNext(t, q)
	if len(owner.calls) != 1 || len(r.search.Results) != 2 || !r.search.Ready || r.tree != diskTree {
		t.Fatalf("multi-volume index/navigation mismatch: calls=%v hits=%v", owner.calls, r.search.Results)
	}
}

func TestResidualCleanProbesOnlyAfterTheUserStartsIt(t *testing.T) {
	r, q := testRoot(t)
	path := filepath.Join(t.TempDir(), "retain")
	if err := os.WriteFile(path, []byte("live app data"), 0600); err != nil {
		t.Fatal(err)
	}
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: path}, residuals.ResidualCacheDir)
	app := residuals.InstalledApp{ID: "example", Name: "Example"}
	unselected := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: path + "-unselected"}, residuals.ResidualCacheDir)
	r.showResiduals(residuals.ResidualScanResult{AppName: app.Name, Items: []residuals.ResidualItem{item, unselected}}, &app)
	r.appsActions().SetResidualSelected("1", false)
	probes := 0
	r.residualAuthority = func(_ context.Context, reviewed residuals.InstalledApp, items []residuals.ResidualItem) bool {
		probes++
		if reviewed.ID != app.ID || len(items) != 1 || items[0].Kind.Path != path {
			t.Error("authority gate did not receive exactly the reviewed app and selected targets")
		}
		return false
	}
	// 勾选并按下清理是显式同意：没有二次确认框，但在此之前不得探测或删除任何东西。
	if probes != 0 {
		t.Fatal("authority probed before the user acted")
	}
	r.requestResidualClean()
	if r.confirming {
		t.Fatal("residual clean still opens a second confirmation")
	}
	dispatchNext(t, q)
	if probes != 1 || r.apps.Cleaning || r.apps.Notice.Get(core.English) == "" {
		t.Fatal("unknown absence did not refuse batch")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "live app data" {
		t.Fatal("live/unknown-owner data removed", err)
	}
	if r.residual.Items[0].Identity != item.Identity {
		t.Fatal("review replaced frozen authority")
	}
}

func TestVenvLoadsPackagesButInstallationInterpreterDoesNot(t *testing.T) {
	r, q := testRoot(t)
	dir := t.TempDir()
	site := filepath.Join(dir, "Lib", "site-packages")
	metadata := filepath.Join(site, "example-1.dist-info", "METADATA")
	python := filepath.Join(dir, "bin", "python")
	if runtime.GOOS == "windows" {
		python = filepath.Join(dir, "Scripts", "python.exe")
	}
	for _, path := range []string{metadata, python} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("Name: example\nVersion: 1\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r.dev.Assets = []core.DevAssetItem{{ID: "venv", Path: dir, Kind: core.DevAssetKind{Type: core.DevVirtualEnv}}, {ID: "install", Kind: core.DevAssetKind{Type: core.DevPythonInterpreter, Scope: core.SiteInstall, SitePackages: &site, Python: python}}}
	r.selectDev("install")
	if r.job != nil {
		t.Fatal("installation interpreter acquired removable package list")
	}
	r.selectDev("venv")
	dispatchNext(t, q)
	packages := r.dev.Packages["venv"]
	if len(packages) != 1 || packages[0].Kind.Name != "example" || r.dev.LoadingSite != "" {
		t.Fatal("venv master/detail package load failed", packages)
	}
}

func TestCacheNormalAndForceRequireDistinctExplicitConfirmations(t *testing.T) {
	r, _ := testRoot(t)
	r.confirmCacheRelease(core.CacheReleasePlan{}, false)
	first := r.confirmation.ID
	if r.confirmation.Kind != view.ConfirmReleaseCache || r.confirmation.Force || r.job != nil {
		t.Fatal("normal cache consent incorrect")
	}
	r.resolveConfirmation(first, false)
	r.confirmCacheRelease(core.CacheReleasePlan{}, true)
	if !r.confirmation.Force || r.confirmation.ID == first || r.job != nil {
		t.Fatal("force escalation reused or bypassed consent")
	}
	r.resolveConfirmation(first, true)
	if !r.confirming || r.job != nil {
		t.Fatal("stale normal consent approved force")
	}
	r.resolveConfirmation(r.confirmation.ID, false)
}

func TestResidualUserDataRequiresOptInNotPermanentDisabling(t *testing.T) {
	r, _ := testRoot(t)
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: filepath.Join(t.TempDir(), "user-data")}, residuals.ResidualContainerDir)
	item.RequiresConfirmation = true
	extension := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualSystemExtension, BundleID: "com.example.driver"}, residuals.ResidualExtensionSource)
	extension.RequiresConfirmation = true
	r.showResiduals(residuals.ResidualScanResult{Items: []residuals.ResidualItem{item, extension}}, nil)
	a := r.appsActions()
	if r.apps.Residuals[0].Selected {
		t.Fatal("user data preselected")
	}
	a.SetResidualSelected("0", true)
	if !r.apps.Residuals[0].Selected {
		t.Fatal("explicit user-data selection was incorrectly disabled")
	}
	a.SelectRecommended()
	if r.apps.Residuals[0].Selected {
		t.Fatal("recommended selection ignored explicit-confirmation policy")
	}
	a.SelectAllResiduals()
	if !r.apps.Residuals[0].Selected || r.apps.Residuals[1].Selected {
		t.Fatal("select-all conflated user data with manual system-extension removal")
	}
	a.ClearResidualSelection()
	if r.apps.Residuals[0].Selected {
		t.Fatal("clear retained user-data selection")
	}
}
