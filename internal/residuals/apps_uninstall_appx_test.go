package residuals

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func TestStoreAppModelAndInventoryRules(t *testing.T) {
	loc := filepath.Join(t.TempDir(), "WindowsApps", "Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe")
	if err := os.MkdirAll(loc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loc, "app.bin"), []byte("1234567890"), 0600); err != nil {
		t.Fatal(err)
	}
	storeApp := InstalledApp{
		ID:                "appx:Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
		Name:              "Sample",
		Version:           "1.0.0.0",
		Publisher:         "Vendor",
		InstallLocation:   &loc,
		RegistryRoot:      AppSystem,
		RegistrySubpath:   "Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
		PackageFamilyName: "Vendor.Sample_8wekyb3d8bbwe",
	}
	if !storeApp.IsAppxPackage() || !storeApp.CanUninstall() {
		t.Fatalf("Store app must be recognized and uninstallable: %+v", storeApp)
	}
	if AppFilterOrphan.Matches(storeApp, NowUnixSecs()) {
		t.Fatal("Store app without UninstallString must not match invalid-uninstaller filter")
	}
	sysCopy := storeApp
	sysCopy.IsSystemComponent = true
	if sysCopy.CanUninstall() {
		t.Fatal("system Store component must not be uninstallable")
	}

	arpCmd := `"C:\Program Files\Sample\uninstall.exe" /S`
	arpApp := InstalledApp{
		ID:              "SampleARP",
		Name:            "Sample",
		Version:         "1.0.0.0",
		RegistryRoot:    AppHKLM,
		UninstallString: &arpCmd,
	}
	enriched := EnrichWindowsAppInventory(context.Background(), []InstalledApp{arpApp, storeApp}, platform.AppActivityIndex{}, nil)
	if len(enriched) != 2 {
		t.Fatalf("Store app must not merge into ARP entry of same name/version: %+v", enriched)
	}
	for _, a := range enriched {
		if a.ID == storeApp.ID {
			if a.UninstallerMissing {
				t.Fatal("Store app marked as UninstallerMissing after enrichment")
			}
			if a.EstimatedSize < 10 {
				t.Fatalf("Store app install size not measured: %d", a.EstimatedSize)
			}
		}
	}
}

func TestStoreAppUninstallStateMachine(t *testing.T) {
	loc := `C:\Program Files\WindowsApps\Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe`
	app := InstalledApp{
		ID:              "appx:Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
		Name:            "Sample",
		InstallLocation: &loc,
		RegistryRoot:    AppSystem,
		RegistrySubpath: "Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
	}

	// 1. Verified absence + no processes succeeds.
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	checks := 0
	err := runStoreAppUninstaller(app, storeUninstallRuntime{
		remove: func(full string) (uint32, string, error) {
			if full != app.RegistrySubpath {
				t.Fatalf("wrong package full name: %q", full)
			}
			return 0, "", nil
		},
		present: func(string) bool {
			checks++
			return checks < 2 // disappears on second check
		},
		processes: func(string, string) bool { return false },
		now:       func() time.Time { return clock },
		sleep:     func(d time.Duration) { clock = clock.Add(d) },
	})
	if err != nil {
		t.Fatalf("expected verified Store uninstall to succeed, got %v", err)
	}

	// 2. Exit 0 while package stays registered must fail as StillRegisteredError.
	clock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	err = runStoreAppUninstaller(app, storeUninstallRuntime{
		remove:    func(string) (uint32, string, error) { return 0, "", nil },
		present:   func(string) bool { return true },
		processes: func(string, string) bool { return false },
		now:       func() time.Time { return clock },
		sleep:     func(d time.Duration) { clock = clock.Add(d) },
	})
	var still *StillRegisteredError
	if !errors.As(err, &still) {
		t.Fatalf("expected StillRegisteredError when package stays present, got %v", err)
	}

	// 3. Package absent while process stays alive fails as ErrUninstallNotSettled.
	clock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	err = runStoreAppUninstaller(app, storeUninstallRuntime{
		remove:    func(string) (uint32, string, error) { return 0, "", nil },
		present:   func(string) bool { return false },
		processes: func(string, string) bool { return true },
		now:       func() time.Time { return clock },
		sleep:     func(d time.Duration) { clock = clock.Add(d) },
	})
	if !errors.Is(err, ErrUninstallNotSettled) {
		t.Fatalf("expected ErrUninstallNotSettled when process stays running, got %v", err)
	}

	// 4. Non-zero PackageManager HRESULT while package stays registered returns typed AppxUninstallError.
	clock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	err = runStoreAppUninstaller(app, storeUninstallRuntime{
		remove:    func(string) (uint32, string, error) { return 0x80073cf3, "dependency conflict", nil },
		present:   func(string) bool { return true },
		processes: func(string, string) bool { return false },
		now:       func() time.Time { return clock },
		sleep:     func(d time.Duration) { clock = clock.Add(d) },
	})
	var appxErr *AppxUninstallError
	if !errors.As(err, &appxErr) || appxErr.Code != 0x80073cf3 || appxErr.Detail != "dependency conflict" {
		t.Fatalf("expected AppxUninstallError(0x80073cf3), got %v", err)
	}

	// 5. Invalid package name or system component must be refused before invoking remove.
	called := false
	bad := app
	bad.RegistrySubpath = "bad;name"
	if err := runStoreAppUninstaller(bad, storeUninstallRuntime{
		remove: func(string) (uint32, string, error) { called = true; return 0, "", nil },
	}); err == nil || called {
		t.Fatalf("invalid package name was not refused: err=%v called=%v", err, called)
	}
	sys := app
	sys.IsSystemComponent = true
	if err := runStoreAppUninstaller(sys, storeUninstallRuntime{
		remove: func(string) (uint32, string, error) { called = true; return 0, "", nil },
	}); err == nil || called {
		t.Fatalf("system component was not refused: err=%v called=%v", err, called)
	}
}

func TestStoreAppResidualScanProtectsWindowsAppsAndTracksSandboxData(t *testing.T) {
	root := t.TempDir()
	winAppsDir := filepath.Join(root, "WindowsApps", "Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe")
	localAppData := filepath.Join(root, "Local")
	pkgSandbox := filepath.Join(localAppData, "Packages", "Vendor.Sample_8wekyb3d8bbwe")
	for _, d := range []string{winAppsDir, pkgSandbox} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgSandbox, "settings.dat"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	app := InstalledApp{
		ID:                "appx:Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
		Name:              "UniqueStoreSample",
		Publisher:         "UniqueStoreVendor",
		InstallLocation:   &winAppsDir,
		RegistryRoot:      AppSystem,
		RegistrySubpath:   "Vendor.Sample_1.0.0.0_x64__8wekyb3d8bbwe",
		PackageFamilyName: "Vendor.Sample_8wekyb3d8bbwe",
	}
	ctxObj := newWindowsResidualContext(app, snapshot)
	items := scanWindowsResidualFiles(context.Background(), app, ctxObj, stubStoreResidualReader{}, windowsResidualRoots{
		data:  []string{localAppData},
		local: localAppData,
	})
	sawSandbox := false
	for _, item := range items {
		p := item.Kind.Path
		if strings.EqualFold(p, winAppsDir) || strings.EqualFold(p, filepath.Dir(winAppsDir)) {
			t.Fatalf("WindowsApps install root must never be proposed as residual target: %s", p)
		}
		if strings.EqualFold(p, pkgSandbox) && item.Source == ResidualAppDataDir && item.Confidence == Certain {
			sawSandbox = true
		}
	}
	if !sawSandbox {
		t.Fatalf("expected Store sandbox data dir %s to be captured as Certain AppDataDir, got %+v", pkgSandbox, items)
	}

	regItems := scanWindowsResidualRegistry(context.Background(), app, ctxObj, stubStoreResidualReader{alwaysKeyExists: true})
	for _, item := range regItems {
		if item.Source == ResidualUninstallEntry {
			t.Fatalf("Store PackageFullName must not be emitted as registry uninstall entry: %+v", item)
		}
	}
}

func TestStoreAppResidualPackageNameHintsArePossibleOnly(t *testing.T) {
	root := t.TempDir()
	winAppsDir := filepath.Join(root, "WindowsApps", "OpenAI.Codex_26.1120.6357.0_x64__2p2nqsd0c76g0")
	localAppData := filepath.Join(root, "Local")
	roamingAppData := filepath.Join(root, "Roaming")
	vendorProduct := filepath.Join(localAppData, "OpenAI", "Codex")
	roamingProduct := filepath.Join(roamingAppData, "Codex")
	localProduct := filepath.Join(localAppData, "Codex")
	for _, d := range []string{winAppsDir, vendorProduct, roamingProduct, localProduct} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	app := InstalledApp{
		ID:                "appx:OpenAI.Codex_26.1120.6357.0_x64__2p2nqsd0c76g0",
		Name:              "ChatGPT",
		Publisher:         "OpenAI",
		InstallLocation:   &winAppsDir,
		RegistryRoot:      AppSystem,
		RegistrySubpath:   "OpenAI.Codex_26.1120.6357.0_x64__2p2nqsd0c76g0",
		PackageFamilyName: "OpenAI.Codex_2p2nqsd0c76g0",
	}
	ctxObj := newWindowsResidualContext(app, snapshot)
	items := scanWindowsResidualFiles(context.Background(), app, ctxObj, stubStoreResidualReader{}, windowsResidualRoots{
		data:  []string{roamingAppData, localAppData},
		local: localAppData,
	})
	want := map[string]bool{
		strings.ToLower(vendorProduct):  false,
		strings.ToLower(roamingProduct): false,
		strings.ToLower(localProduct):   false,
	}
	for _, item := range items {
		k := strings.ToLower(item.Kind.Path)
		if _, ok := want[k]; ok {
			if item.Confidence != Possible || item.Source != ResidualLikelyAppDataDir {
				t.Fatalf("Store package-name hint must stay Possible/Likely, got %+v", item)
			}
			want[k] = true
		}
	}
	for path, found := range want {
		if !found {
			t.Fatalf("expected Store package-name hint %s to be surfaced as Possible, got %+v", path, items)
		}
	}
}

type stubStoreResidualReader struct {
	alwaysKeyExists bool
}

func (s stubStoreResidualReader) KeyExists(string, string) bool                   { return s.alwaysKeyExists }
func (s stubStoreResidualReader) Subkeys(string, string) []string                 { return nil }
func (s stubStoreResidualReader) SubkeysChecked(string, string) ([]string, error) { return nil, nil }
func (s stubStoreResidualReader) Values(string, string) map[string]string         { return nil }
func (s stubStoreResidualReader) Value(string, string, string) string             { return "" }
func (s stubStoreResidualReader) Expand(v string) string                          { return v }
func (s stubStoreResidualReader) ShortcutTargets(string, string) bool             { return false }
