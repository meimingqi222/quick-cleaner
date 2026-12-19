package residuals

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"testing"
)

func macResidualFixtureCleaner(trash string) macResidualCleaner {
	return macResidualCleaner{
		needsPrivilege: func(string) bool { return false },
		bootout:        func(context.Context, string) {},
		deactivate:     func(context.Context, ResidualKind) cleaner.CleanResult { return cleaner.CleanManualAction },
		elevated: func(_ context.Context, paths []string, allowed func(string) bool) map[string]bool {
			removed := map[string]bool{}
			for _, path := range paths {
				if allowed(path) && os.Remove(path) == nil {
					removed[path] = true
				}
			}
			return removed
		},
		dispose: func(path string, disposal cleaner.Disposal, progress *cleaner.CleanProgress) cleaner.CleanResult {
			if disposal != cleaner.RecycleBin {
				return cleaner.Dispose(path, disposal, progress)
			}
			return cleaner.RecyclePathWith(path, progress, func(path string) error { return os.Rename(path, filepath.Join(trash, filepath.Base(path))) })
		},
		disposeRelaxed: func(path string, disposal cleaner.Disposal, progress *cleaner.CleanProgress) cleaner.CleanResult {
			vacant := func(string) (bool, bool) { return false, true }
			probe := func(path string) bool {
				return cleaner.LiveDatabaseWithProbe(path, vacant, false)
			}
			if disposal == cleaner.Permanent {
				return cleaner.CleanPathProbing(path, progress, probe, vacant)
			}
			if disposal != cleaner.RecycleBin {
				return cleaner.Dispose(path, disposal, progress)
			}
			return cleaner.RecyclePathProbing(path, progress,
				func(path string) error { return os.Rename(path, filepath.Join(trash, filepath.Base(path))) },
				probe,
			)
		},
	}
}

func TestMacResidualCleanupRequiresCurrentIdentityAndKnownVacancy(t *testing.T) {
	for _, mode := range []string{"selected", "missing-identity", "replaced", "busy", "unknown", "no-probe", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			trash := t.TempDir()
			path := filepath.Join(root, "selected-state")
			sourceFixtureFile(t, path, "selected data")
			item := CertainResidual(ResidualKind{Type: ResidualFile, Path: path}, ResidualAppSupportDir)
			if item.Identity == nil {
				t.Fatal("fixture has no identity")
			}
			spot := map[string]cleaner.SpotCheck{path: cleaner.SpotClear}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch mode {
			case "missing-identity":
				item.Identity = nil
			case "replaced":
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				sourceFixtureFile(t, path, "replacement")
			case "busy":
				spot[path] = cleaner.SpotBusy
			case "unknown":
				spot[path] = cleaner.SpotUnknown
			case "no-probe":
				delete(spot, path)
			case "canceled":
				cancel()
			}
			progress := cleaner.NewCleanProgress(1, 0)
			report := cleanMacResidualsWith(ctx, []ResidualItem{item}, progress, spot, macResidualFixtureCleaner(trash))
			if mode == "selected" {
				data, err := os.ReadFile(filepath.Join(trash, filepath.Base(path)))
				if report.OK != 1 || len(report.Failed) != 0 || err != nil || string(data) != "selected data" {
					t.Fatalf("selected file must be restorable in trash: %+v data=%q err=%v", report, data, err)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) || progress.Files.Load() != 1 || progress.Bytes.Load() != 0 {
					t.Fatalf("recycling must verify disappearance without claiming released bytes: %+v %v", progress.Snapshot(), err)
				}
			} else {
				if _, err := os.Lstat(path); err != nil || report.OK != 0 || mode != "canceled" && len(report.Failed) != 1 {
					t.Fatalf("unsafe/canceled target must survive: %+v %v", report, err)
				}
			}
		})
	}
}

func TestMacResidualCleanupRechecksAfterLaunchAgentShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "com.example.agent.plist")
	sourceFixtureFile(t, path, "registered agent")
	item := CertainResidual(ResidualKind{Type: ResidualFile, Path: path}, ResidualLaunchAgent)
	native := macResidualFixtureCleaner(t.TempDir())
	native.bootout = func(context.Context, string) {
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		sourceFixtureFile(t, path, "new agent registered by shutdown")
	}
	report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{path: cleaner.SpotClear}, native)
	data, err := os.ReadFile(path)
	if report.OK != 0 || len(report.Failed) != 1 || err != nil || string(data) != "new agent registered by shutdown" {
		t.Fatalf("shutdown replacement must not inherit deletion authority: %+v %q %v", report, data, err)
	}
}

// SMAppService/BTM-registered helpers have no plist residual: the scan finds
// their data dirs but no agent file, so the daemon keeps respawning and its
// sqlite WAL stays fresh. The cleaner must boot the launchd jobs bound to the
// owner identity, then accept occupancy alone as the database gate — a WAL
// mtime under an hour after a proven unload is shutdown residue, not a live
// writer.
func TestMacResidualCleanupBootsOwnedLaunchdJobAndDropsFreshDatabase(t *testing.T) {
	trash := t.TempDir()
	dir := t.TempDir()
	dbDir := filepath.Join(dir, "com.macpaw.app.healthmonitor")
	if err := os.MkdirAll(dbDir, 0700); err != nil {
		t.Fatal(err)
	}
	sourceFixtureFile(t, filepath.Join(dbDir, "httpstorages.sqlite"), "main")
	sourceFixtureFile(t, filepath.Join(dbDir, "httpstorages.sqlite-wal"), "fresh wal")
	owner := "com.macpaw.app.healthmonitor"
	item := CertainResidual(ResidualKind{Type: ResidualDirectory, Path: dbDir}, ResidualOther).ForBundle(owner)
	booted := map[string]bool{owner: true}
	native := macResidualFixtureCleaner(trash)
	report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{dbDir: cleaner.SpotClear}, native, booted)
	if report.OK != 1 || len(report.Failed) != 0 {
		t.Fatalf("booted owner's fresh database must clean: %+v", report)
	}
	if _, err := os.Lstat(dbDir); !os.IsNotExist(err) {
		t.Fatal("directory survived the booted-owner clean")
	}

	// Without proof the writer was unloaded, the same fresh WAL still refuses.
	dir2 := t.TempDir()
	dbDir2 := filepath.Join(dir2, "com.macpaw.app.healthmonitor")
	if err := os.MkdirAll(dbDir2, 0700); err != nil {
		t.Fatal(err)
	}
	sourceFixtureFile(t, filepath.Join(dbDir2, "httpstorages.sqlite"), "main")
	sourceFixtureFile(t, filepath.Join(dbDir2, "httpstorages.sqlite-wal"), "fresh wal")
	item2 := PossibleResidual(ResidualKind{Type: ResidualDirectory, Path: dbDir2}, ResidualOther).ForBundle(owner)
	report = cleanMacResidualsWith(context.Background(), []ResidualItem{item2}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{dbDir2: cleaner.SpotClear}, macResidualFixtureCleaner(trash))
	if report.OK != 0 || len(report.Failed) != 1 {
		t.Fatalf("unbooted fresh database must refuse: %+v", report)
	}
	if _, err := os.Lstat(dbDir2); err != nil {
		t.Fatal("unbooted database was removed")
	}

	// A different owner's booted label must never relax this item.
	item3 := PossibleResidual(ResidualKind{Type: ResidualDirectory, Path: dbDir2}, ResidualOther).ForBundle(owner)
	foreign := map[string]bool{"com.other.agent": true}
	report = cleanMacResidualsWith(context.Background(), []ResidualItem{item3}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{dbDir2: cleaner.SpotClear}, macResidualFixtureCleaner(trash), foreign)
	if report.OK != 0 || len(report.Failed) != 1 {
		t.Fatalf("foreign bootout relaxed the guard: %+v", report)
	}
}

// Component boundaries limit which launchd labels belong to an app; this
// relationship alone does not authorize relaxing an individual database guard.
func TestResidualLabelOwnedByComponentBoundary(t *testing.T) {
	for label, id := range map[string]string{
		"com.macpaw.cleanmymac5":               "com.macpaw.cleanmymac5",
		"com.macpaw.cleanmymac5.healthmonitor": "com.macpaw.cleanmymac5",
		"Com.Macpaw.CleanMyMac5.Menu":          "com.macpaw.cleanmymac5",
		"com.macpaw.cleanmymac5.menu":          "Com.Macpaw.CleanMyMac5",
	} {
		if !residualLabelOwnedBy(label, id) {
			t.Fatalf("%q should belong to %q", label, id)
		}
	}
	for label, id := range map[string]string{
		"com.macpaw.cleanmymac5x":   "com.macpaw.cleanmymac5",
		"com.macpaw.cleanmymac":     "com.macpaw.cleanmymac5",
		"com.other.cleanmymac5.a":   "com.macpaw.cleanmymac5",
		"com.macpaw.cleanmymac5x.a": "com.macpaw.cleanmymac5",
	} {
		if residualLabelOwnedBy(label, id) {
			t.Fatalf("%q must not belong to %q", label, id)
		}
	}
}

func TestMacResidualCleanupRejectsMixedSnapshotsAndAllowsPermissionOnlyElevation(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	other := core.ClonePlanValue(*snapshot)
	a, b := core.NewRuleRef(snapshot, "residual-macos", ""), core.NewRuleRef(&other, "residual-macos", "")
	path := filepath.Join(t.TempDir(), "owned-data")
	sourceFixtureFile(t, path, "retain")
	item := CertainResidual(ResidualKind{Type: ResidualFile, Path: path}, ResidualAppSupportDir)
	item.Rule = &a
	extension := CertainResidual(ResidualKind{Type: ResidualSystemExtension, BundleID: "com.example.driver"}, ResidualExtensionSource)
	extension.Rule = &b
	trash := t.TempDir()
	native := macResidualFixtureCleaner(trash)
	report := cleanMacResidualsWith(context.Background(), []ResidualItem{item, extension}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{path: cleaner.SpotClear}, native)
	if report.OK != 0 || len(report.Failed) != 2 || len(report.Manual) != 0 {
		t.Fatalf("a mixed generation must reject the whole batch: %+v", report)
	}
	native.needsPrivilege = func(string) bool { return true }
	report = cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{path: cleaner.SpotClear}, native)
	if _, err := os.Lstat(path); !os.IsNotExist(err) || report.OK != 1 || len(report.Failed) != 0 {
		t.Fatalf("reviewed safe path with permission-only elevation must clean: %+v %v", report, err)
	}
	if data, err := os.ReadFile(filepath.Join(trash, filepath.Base(path))); err != nil || string(data) != "retain" {
		t.Fatalf("recyclable data was not retained in Trash: %v", err)
	}
	extension.Rule = &a
	report = cleanMacResidualsWith(context.Background(), []ResidualItem{extension}, cleaner.NewCleanProgress(0, 0), nil, native)
	if report.OK != 0 || len(report.Manual) != 1 || report.Manual[0].ID != extension.Kind.BundleID || report.Manual[0].Path != "" {
		t.Fatalf("manual extension must use an opaque ID, never a filesystem path: %+v", report)
	}
}

func TestMacResidualBootoutKeepsSiblingDatabaseGuard(t *testing.T) {
	home := t.TempDir()
	sibling := filepath.Join(home, "Library", "Caches", "com.vendor.Other")
	sourceFixtureFile(t, filepath.Join(sibling, "cache.sqlite"), "db")
	sourceFixtureFile(t, filepath.Join(sibling, "cache.sqlite-wal"), "fresh wal")
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	app := InstalledApp{ID: "com.vendor.Selected", RegistrySubpath: "com.vendor.Selected", Name: "Selected"}
	result, err := scanMacAppResidualsIn(context.Background(), app, macResidualRoots{home: home}, macResidualEvidence{}, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		if item.Kind.Path == sibling {
			if item.Confidence != Possible {
				t.Fatal("unexpected fixture confidence")
			}
			if residualRelaxDatabaseGuard(item, map[string]bool{"com.vendor.Selected.Agent": true}) {
				t.Fatalf("booting Selected.Agent relaxed fresh-database guard for sibling Other; owner=%v confidence=%v", item.OwnerBundleID, item.Confidence)
			}
			return
		}
	}
	t.Fatal("fixture failed to exercise vendor sibling candidate")
}

func TestMacResidualElevationAcceptsPermissionOnlyTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache")
	sourceFixtureFile(t, path, "cache")
	if cleaner.IsProtected(path) || cleaner.IsElevatedResidualTarget(path) {
		t.Fatal("invalid fixture")
	}
	item := CertainResidual(ResidualKind{Type: ResidualFile, Path: path}, ResidualCacheDir).ForBundle("com.example.app")
	native := macResidualFixtureCleaner(t.TempDir())
	native.needsPrivilege = func(string) bool { return true }
	called, allowed := false, false
	native.elevated = func(_ context.Context, paths []string, authorize func(string) bool) map[string]bool {
		called, allowed = true, authorize(paths[0])
		return nil
	}
	report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{path: cleaner.SpotClear}, native)
	if !called || !allowed {
		t.Fatalf("permission-only elevated target rejected: called=%v allowed=%v failures=%+v", called, allowed, report.Failed)
	}
}

func TestMacResidualDatabaseRelaxationRequiresExactConfirmedWriter(t *testing.T) {
	owner := "com.vendor.app.helper"
	certain := CertainResidual(ResidualKind{Type: ResidualDirectory}, ResidualCacheDir).ForBundle(owner)
	possible := PossibleResidual(ResidualKind{Type: ResidualDirectory}, ResidualCacheDir).ForBundle(owner)
	for _, tc := range []struct {
		name string
		item ResidualItem
		jobs map[string]bool
		want bool
	}{
		{"exact", certain, map[string]bool{owner: true}, true},
		{"inferred", possible, map[string]bool{owner: true}, false},
		{"no-owner", CertainResidual(ResidualKind{}, ResidualCacheDir), map[string]bool{owner: true}, false},
		{"updater", certain, map[string]bool{owner + ".updater": true}, false},
		{"parent", certain, map[string]bool{"com.vendor.app": true}, false},
		{"failed", certain, map[string]bool{owner: false}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := residualRelaxDatabaseGuard(tc.item, tc.jobs); got != tc.want {
				t.Fatalf("relaxation=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestMacPermissionOnlyElevationKeepsIdentityAndDatabaseGuards(t *testing.T) {
	for _, mode := range []string{"fresh-db", "replaced", "protected"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "target")
			if mode == "fresh-db" {
				sourceFixtureFile(t, filepath.Join(path, "cache.sqlite"), "db")
				sourceFixtureFile(t, filepath.Join(path, "cache.sqlite-wal"), "wal")
			} else {
				sourceFixtureFile(t, path, "original")
			}
			item := CertainResidual(ResidualKind{Type: ResidualDirectory, Path: path}, ResidualCacheDir).ForBundle("com.example.app")
			if mode == "replaced" {
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				sourceFixtureFile(t, path, "replacement")
			} else if mode == "protected" {
				item = CertainResidual(ResidualKind{Type: ResidualDirectory, Path: string(filepath.Separator)}, ResidualOther)
			}
			native := macResidualFixtureCleaner(t.TempDir())
			native.needsPrivilege = func(string) bool { return true }
			authorized := false
			native.elevated = func(_ context.Context, paths []string, allow func(string) bool) map[string]bool {
				for _, p := range paths {
					authorized = authorized || allow(p)
				}
				return nil
			}
			native.dispose = func(string, cleaner.Disposal, *cleaner.CleanProgress) cleaner.CleanResult {
				return cleaner.CleanSkipped
			}
			report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{item.Kind.Path: cleaner.SpotClear}, native)
			if authorized || report.OK != 0 {
				t.Fatalf("unsafe elevated target authorized: %v %+v", authorized, report)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("fixture was changed", err)
			}
		})
	}
}

func TestResidualDisposalSeparatesProvenCachesFromUserDataAndPossibleItems(t *testing.T) {
	owner := "com.example.app"
	for _, src := range []ResidualSource{ResidualCacheDir, ResidualLogDir, ResidualRecentDocumentList} {
		// Proven exact Bundle ID owner -> Permanent.
		if got := residualDisposal(CertainResidual(ResidualKind{Type: ResidualDirectory}, src).ForBundle(owner)); got != cleaner.Permanent {
			t.Fatalf("certain exact-owner %s disposal=%s want=%s", src, got, cleaner.Permanent)
		}
		// Display-name / slug match without exact Bundle ID owner -> RecycleBin.
		if got := residualDisposal(CertainResidual(ResidualKind{Type: ResidualDirectory}, src)); got != cleaner.RecycleBin {
			t.Fatalf("certain name-only %s disposal=%s want=%s", src, got, cleaner.RecycleBin)
		}
		// Possible / unverified candidate (even with owner) -> RecycleBin.
		if got := residualDisposal(PossibleResidual(ResidualKind{Type: ResidualDirectory}, src).ForBundle(owner)); got != cleaner.RecycleBin {
			t.Fatalf("possible %s disposal=%s want=%s", src, got, cleaner.RecycleBin)
		}
	}
	for _, src := range []ResidualSource{ResidualAppSupportDir, ResidualContainerDir, ResidualPreferenceFile, ResidualLaunchAgent, ResidualCrashDump, ResidualPrefetchFile, ResidualOther} {
		if got := residualDisposal(CertainResidual(ResidualKind{Type: ResidualDirectory}, src).ForBundle(owner)); got != cleaner.RecycleBin {
			t.Fatalf("certain %s disposal=%s want=%s", src, got, cleaner.RecycleBin)
		}
	}

	// Windows residual clean plan keeps filesystem targets in RecycleBin (matching MoveToTrash executor).
	for _, src := range []ResidualSource{ResidualCacheDir, ResidualCrashDump, ResidualPrefetchFile} {
		winItem := CertainResidual(ResidualKind{Type: ResidualFile, Path: filepath.Join(t.TempDir(), "item")}, src)
		plan := windowsResidualCleanPlan(winItem)
		targets := plan.Targets()
		if len(targets) != 1 || targets[0].Disposal != cleaner.RecycleBin {
			t.Fatalf("windows plan for %s must stay RecycleBin: %+v", src, targets)
		}
	}

	root := t.TempDir()
	trash := t.TempDir()
	exactCacheDir := filepath.Join(root, "com.example.app")
	slugCacheDir := filepath.Join(root, "Foo-Bar")
	appDataDir := filepath.Join(root, "com.example.appdata")
	possibleCacheDir := filepath.Join(root, "com.example.possible")
	sourceFixtureFile(t, filepath.Join(exactCacheDir, "blob.bin"), "cache-bytes")
	sourceFixtureFile(t, filepath.Join(exactCacheDir, "Cache.db"), "sqlite")
	sourceFixtureFile(t, filepath.Join(exactCacheDir, "Cache.db-wal"), "fresh-wal")
	sourceFixtureFile(t, filepath.Join(slugCacheDir, "blob.bin"), "slug-cache")
	sourceFixtureFile(t, filepath.Join(appDataDir, "user.json"), "user-data")
	sourceFixtureFile(t, filepath.Join(possibleCacheDir, "maybe.bin"), "possible-data")

	items := []ResidualItem{
		CertainResidual(ResidualKind{Type: ResidualDirectory, Path: exactCacheDir}, ResidualCacheDir).ForBundle(owner),
		CertainResidual(ResidualKind{Type: ResidualDirectory, Path: slugCacheDir}, ResidualCacheDir),
		CertainResidual(ResidualKind{Type: ResidualDirectory, Path: appDataDir}, ResidualAppSupportDir).ForBundle(owner),
		PossibleResidual(ResidualKind{Type: ResidualDirectory, Path: possibleCacheDir}, ResidualCacheDir).ForBundle(owner),
	}
	spot := map[string]cleaner.SpotCheck{
		exactCacheDir: cleaner.SpotClear, slugCacheDir: cleaner.SpotClear,
		appDataDir: cleaner.SpotClear, possibleCacheDir: cleaner.SpotClear,
	}
	progress := cleaner.NewCleanProgress(4, 0)
	// Booted owner relaxes fresh-WAL guard recursively through permanent DeleteTree too.
	report := cleanMacResidualsWith(context.Background(), items, progress, spot, macResidualFixtureCleaner(trash), map[string]bool{owner: true})
	if report.OK != 4 || len(report.Failed) != 0 {
		t.Fatalf("residual clean failed: %+v", report)
	}
	if _, err := os.Lstat(exactCacheDir); !os.IsNotExist(err) {
		t.Fatalf("exact-owner cache dir with booted fresh SQLite was only partially cleaned: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(trash, filepath.Base(exactCacheDir))); !os.IsNotExist(err) {
		t.Fatalf("exact-owner cache dir should be deleted permanently, not moved to trash: %v", err)
	}
	if progress.Bytes.Load() == 0 {
		t.Fatal("permanent deletion of proven cache dir did not credit released bytes")
	}
	for _, keptInTrash := range []string{slugCacheDir, appDataDir, possibleCacheDir} {
		if _, err := os.Lstat(filepath.Join(trash, filepath.Base(keptInTrash))); err != nil {
			t.Fatalf("%s must remain recoverable in trash: %v", keptInTrash, err)
		}
	}
}

func TestOwnershipEvidenceMatrixForDisposalRelaxationAndMacScan(t *testing.T) {
	owner := "com.example.foobar"

	// 1. Table-driven verification of residualDisposal and residualRelaxDatabaseGuard
	// across all OwnershipEvidence levels.
	evidences := []OwnershipEvidence{
		EvidenceUnknown,
		EvidenceOrphanHeuristic,
		EvidenceVendorFamily,
		EvidenceNameSlug,
		EvidenceDisplayName,
		EvidenceDeclaredRule,
		EvidenceAssociatedService,
		EvidenceExactBundleID,
	}
	for _, ev := range evidences {
		for _, conf := range []Confidence{Possible, Certain} {
			for _, src := range []ResidualSource{ResidualCacheDir, ResidualLogDir, ResidualRecentDocumentList, ResidualAppSupportDir, ResidualCrashDump, ResidualLaunchDaemon} {
				item := NewResidualItem(ResidualKind{Type: ResidualDirectory}, src, conf).WithEvidence(ev).ForBundle(owner)
				// ForBundle skips upgrading Evidence when ev != EvidenceUnknown;
				// verify explicitly that non-ExactBundleID evidence keeps RecycleBin.
				wantPermanent := conf == Certain && ev == EvidenceExactBundleID &&
					(src == ResidualCacheDir || src == ResidualLogDir || src == ResidualRecentDocumentList)
				if ev == EvidenceUnknown && conf == Certain {
					// Legacy callers passing CertainResidual(...).ForBundle(owner)
					// receive EvidenceExactBundleID by contract.
					wantPermanent = src == ResidualCacheDir || src == ResidualLogDir || src == ResidualRecentDocumentList
				}
				got := residualDisposal(item)
				if wantPermanent && got != cleaner.Permanent {
					t.Fatalf("disposal(ev=%d, conf=%d, src=%s)=%s want=Permanent", ev, conf, src, got)
				}
				if !wantPermanent && got != cleaner.RecycleBin {
					t.Fatalf("disposal(ev=%d, conf=%d, src=%s)=%s want=RecycleBin", ev, conf, src, got)
				}

				wantRelax := conf == Certain && (ev == EvidenceExactBundleID || ev == EvidenceUnknown)
				gotRelax := residualRelaxDatabaseGuard(item, map[string]bool{owner: true})
				if gotRelax != wantRelax {
					t.Fatalf("relax(ev=%d, conf=%d, src=%s)=%v want=%v", ev, conf, src, gotRelax, wantRelax)
				}
			}
		}
	}

	// 2. End-to-end macOS scan tagging: Foo-Bar vs FooBar slug normalization must
	// get EvidenceNameSlug/EvidenceDisplayName and remain RecycleBin, while
	// exact bundle ID cache gets EvidenceExactBundleID and Permanent.
	roots, snapshot := macResidualFixture(t)
	lib := filepath.Join(roots.home, "Library")
	exactCache := filepath.Join(lib, "Caches", owner)
	displayCache := filepath.Join(lib, "Caches", "Foo-Bar")
	slugCache := filepath.Join(lib, "Caches", "FooBar")
	crashSlug := filepath.Join(lib, "Application Support", "CrashReporter", "Foo-Bar_12345678-1234-1234-1234-1234567890AB.plist")
	familyCache := filepath.Join(lib, "Caches", "com.example.sibling")
	declaredBugsnag := filepath.Join(lib, "Application Support", "com.bugsnag.Bugsnag", owner)
	for _, p := range []string{
		filepath.Join(exactCache, "data"),
		filepath.Join(displayCache, "data"),
		filepath.Join(slugCache, "data"),
		crashSlug,
		filepath.Join(familyCache, "data"),
		filepath.Join(declaredBugsnag, "crumb"),
	} {
		sourceFixtureFile(t, p, "fixture")
	}

	app := InstalledApp{Name: "Foo-Bar", RegistrySubpath: owner}
	result, err := scanMacAppResidualsIn(context.Background(), app, roots, macResidualEvidence{readPlist: os.ReadFile}, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]ResidualItem{}
	for _, item := range result.Items {
		byPath[item.Kind.Path] = item
	}

	checkItem := func(path string, wantEv OwnershipEvidence, wantDisp cleaner.Disposal) {
		t.Helper()
		item, ok := byPath[path]
		if !ok {
			t.Fatalf("missing scanned item %s", path)
		}
		if item.Evidence != wantEv {
			t.Fatalf("%s evidence=%d want=%d (item=%+v)", path, item.Evidence, wantEv, item)
		}
		if got := residualDisposal(item); got != wantDisp {
			t.Fatalf("%s disposal=%s want=%s", path, got, wantDisp)
		}
	}
	checkItem(exactCache, EvidenceExactBundleID, cleaner.Permanent)
	checkItem(displayCache, EvidenceDisplayName, cleaner.RecycleBin)
	checkItem(slugCache, EvidenceNameSlug, cleaner.RecycleBin)
	checkItem(crashSlug, EvidenceNameSlug, cleaner.RecycleBin)
	checkItem(familyCache, EvidenceVendorFamily, cleaner.RecycleBin)
	checkItem(declaredBugsnag, EvidenceDeclaredRule, cleaner.RecycleBin)
}

func TestMacPrivilegeCannotEscalateTrashToUnlink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keep")
	sourceFixtureFile(t, path, "untouched")
	k := ResidualKind{Type: ResidualFile, Path: path}
	for _, item := range []ResidualItem{
		CertainResidual(k, ResidualAppSupportDir).ForBundle("com.example.app"),
		CertainResidual(k, ResidualCacheDir).WithEvidence(EvidenceDisplayName),
		PossibleResidual(k, ResidualLogDir).ForBundle("com.example.app"),
	} {
		native := macResidualFixtureCleaner(t.TempDir())
		native.needsPrivilege = func(string) bool { return true }
		native.elevated = func(context.Context, []string, func(string) bool) map[string]bool {
			t.Fatal("attempted permanent removal instead of Trash")
			return nil
		}
		attempted := false
		native.dispose = func(_ string, mode cleaner.Disposal, _ *cleaner.CleanProgress) cleaner.CleanResult {
			if mode != cleaner.RecycleBin {
				t.Fatalf("mode = %v", mode)
			}
			attempted = true
			return cleaner.CleanFailed
		}
		report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), map[string]cleaner.SpotCheck{path: cleaner.SpotClear}, native)
		if !attempted || report.OK != 0 || len(report.Failed) != 1 {
			t.Fatalf("failed recycle: %+v", report)
		}
	}
}
