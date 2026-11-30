package core

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func vsProduct(code, name, version string, cached bool) platform.MSIProduct {
	return platform.MSIProduct{
		ProductCode: code, ProductName: name, Version: version, Publisher: "Microsoft Corporation",
		CachedPackagePresent: cached, CachedPackageValid: cached,
	}
}

func TestVisualStudio2012SuiteAggregatesOnlyCuratedMSIFamily(t *testing.T) {
	root := t.TempDir()
	products := []platform.MSIProduct{
		vsProduct("{MAIN}", "Microsoft Visual Studio Ultimate 2012", "11.0.50727", true),
		vsProduct("{LP}", "Microsoft Visual Studio Ultimate 2012 - 简体中文", "11.0.50727", true),
		vsProduct("{CORE}", "Microsoft Visual Studio 2012 Devenv", "11.0.50727", true),
		vsProduct("{VCPP}", "Microsoft Visual C++ 2012 x64 Debug Runtime - 11.0.50727", "11.0.50727", true),
		vsProduct("{VS2013}", "Microsoft Visual Studio Ultimate 2013", "12.0.40660", true),
	}
	products[2].InstallLocation = root
	suites := BuildSuiteInstallations(products, nil)
	if len(suites) != 1 {
		t.Fatalf("suites=%d, want 1", len(suites))
	}
	suite := suites[0]
	if !suite.CanRecover() || suite.State != SuiteRecoveryMSICache {
		t.Fatalf("suite is not recoverable: state=%v missing=%v", suite.State, suite.Missing)
	}
	codes := []string{}
	for _, product := range suite.Products {
		codes = append(codes, product.Product.ProductCode)
	}
	want := []string{"{LP}", "{CORE}", "{MAIN}"}
	if !slices.Equal(codes, want) {
		t.Fatalf("codes=%v, want ordered curated family %v", codes, want)
	}
	if len(suite.Missing) != 0 {
		t.Fatalf("unexpected missing cache: %v", suite.Missing)
	}
	if len(suite.InstallLocations) == 0 || filepath.Clean(suite.InstallLocations[0]) != filepath.Clean(root) {
		t.Fatalf("install locations=%v, want %s", suite.InstallLocations, root)
	}
}

func TestVisualStudio2012SuiteIncompleteWhenAnyCacheInvalid(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{MAIN}", "Microsoft Visual Studio Ultimate 2012", "11.0.50727", true),
		vsProduct("{CORE}", "Microsoft Visual Studio 2012 Devenv", "11.0.50727", false),
	}
	suites := BuildSuiteInstallations(products, nil)
	if len(suites) != 1 {
		t.Fatalf("suites=%d, want 1", len(suites))
	}
	if suites[0].CanRecover() || suites[0].State != SuiteRecoveryIncomplete || len(suites[0].Missing) != 1 {
		t.Fatalf("state=%v can=%v missing=%v", suites[0].State, suites[0].CanRecover(), suites[0].Missing)
	}
}

func TestSuiteInstallLocationCoversShortcutDiscoveredExecutable(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "Common7", "IDE", "devenv.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	suite := suiteTestApp("{A}")
	suite.InstallLocation = &root
	registered := []InstalledApp{suite}
	apps := discoverAppCandidates(t.Context(), registered, []platform.ShortcutAppEvidence{{Shortcut: filepath.Join(root, "Visual Studio 2012.lnk"), Target: exe}}, func(path string) (string, bool) { return path, true }, nil)
	if len(apps) != 0 {
		t.Fatalf("suite-covered executable became an unregistered app: %#v", apps)
	}
}

type fakeMSIRuntime struct {
	installed map[string]platform.MSIProduct
	calls     []string
	argv      [][]string
	failAt    string
	exit      uint32
}

func suiteRuntime(installed map[string]platform.MSIProduct) (suiteUninstallRuntime, *fakeMSIRuntime) {
	fake := &fakeMSIRuntime{installed: installed}
	now := time.Now()
	return suiteUninstallRuntime{
		executable: func(_ string, args []string) (uint32, error) {
			code := args[1]
			fake.calls = append(fake.calls, code)
			fake.argv = append(fake.argv, slices.Clone(args))
			if code == fake.failAt {
				if fake.exit != 0 {
					return fake.exit, nil
				}
				return 99, nil
			}
			delete(fake.installed, code)
			return 0, nil
		},
		product: func(code string) (platform.MSIProduct, bool) {
			p, ok := fake.installed[code]
			return p, ok
		},
		msiexec: func() string { return `C:\Windows\System32\msiexec.exe` },
		now:     func() time.Time { return now },
		sleep:   func(time.Duration) { now = now.Add(time.Second) },
	}, fake
}

func suiteTestApp(codes ...string) InstalledApp {
	suite := SuiteInstallation{ID: "suite", Name: "Suite", State: SuiteRecoveryMSICache}
	for i, code := range codes {
		suite.Products = append(suite.Products, SuiteProduct{Order: i, Role: SuiteProductCore, Product: platform.MSIProduct{ProductCode: code, ProductName: "P" + code, CachedPackagePresent: true, CachedPackageValid: true}})
	}
	return InstalledApp{Name: "Suite", Suite: &suite}
}

func suiteProducts(codes ...string) map[string]platform.MSIProduct {
	out := map[string]platform.MSIProduct{}
	for _, code := range codes {
		out[code] = platform.MSIProduct{ProductCode: code, ProductName: "P" + code, CachedPackagePresent: true, CachedPackageValid: true}
	}
	return out
}

func TestSuiteRecoveryExecutesExactProductCodesAndVerifies(t *testing.T) {
	runtime, fake := suiteRuntime(suiteProducts("{A}", "{B}"))
	err := runSuiteRecoveryUninstaller(suiteTestApp("{A}", "{B}"), runtime)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.calls, []string{"{A}", "{B}"}) {
		t.Fatalf("calls=%v", fake.calls)
	}
}

func TestSuiteRecoveryStopsOnFirstFailedStep(t *testing.T) {
	runtime, fake := suiteRuntime(suiteProducts("{A}", "{B}"))
	fake.failAt, fake.exit = "{A}", 5
	err := runSuiteRecoveryUninstaller(suiteTestApp("{A}", "{B}"), runtime)
	var step *SuiteStepError
	if !errors.As(err, &step) || step.ExitCode != 5 {
		t.Fatalf("err=%v, want SuiteStepError", err)
	}
	if !slices.Equal(fake.calls, []string{"{A}"}) {
		t.Fatalf("later step executed despite failure: %v", fake.calls)
	}
}

func TestSuiteRecoveryRefreshesCacheValidationBeforeExecution(t *testing.T) {
	products := suiteProducts("{A}")
	p := products["{A}"]
	p.CachedPackageValid = false
	products["{A}"] = p
	runtime, fake := suiteRuntime(products)
	err := runSuiteRecoveryUninstaller(suiteTestApp("{A}"), runtime)
	var invalid *SuiteCacheInvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("err=%v, want SuiteCacheInvalidError", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("executed invalid cache: %v", fake.calls)
	}
}

func TestSuiteRecoveryDoesNotTrustExitZero(t *testing.T) {
	products := suiteProducts("{A}")
	runtime, _ := suiteRuntime(products)
	runtime.executable = func(string, []string) (uint32, error) { return 0, nil }
	err := runSuiteRecoveryUninstaller(suiteTestApp("{A}"), runtime)
	var incomplete *SuiteStepIncompleteError
	if !errors.As(err, &incomplete) {
		t.Fatalf("err=%v, want SuiteStepIncompleteError", err)
	}
}

// Burn-chained MSIs exit 0 and log a successful removal while doing nothing
// unless IGNOREDEPENDENCIES=ALL is passed (real-machine evidence in the note).
func TestSuiteRecoveryPassesIgnoreDependenciesToMsiexec(t *testing.T) {
	runtime, fake := suiteRuntime(suiteProducts("{A}"))
	if err := runSuiteRecoveryUninstaller(suiteTestApp("{A}"), runtime); err != nil {
		t.Fatal(err)
	}
	if len(fake.argv) != 1 {
		t.Fatalf("argv=%v", fake.argv)
	}
	args := fake.argv[0]
	if !slices.Contains(args, "IGNOREDEPENDENCIES=ALL") {
		t.Fatalf("msiexec args %v lack IGNOREDEPENDENCIES=ALL: Burn-chained packages silently no-op without it", args)
	}
	if len(args) < 2 || args[0] != "/x" || args[1] != "{A}" {
		t.Fatalf("msiexec args %v must start with /x and the exact product code", args)
	}
}

// After every suite product is uninstalled, leftover install evidence must keep
// the suite row listed so the user can still trigger residual scanning;
// otherwise canceling the residual panel strands the leftovers with no way back.
func TestSuiteRowSurvivesProductRemovalWhenInstallEvidenceRemains(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "Microsoft Visual Studio 11.0")
	if err := os.MkdirAll(install, 0700); err != nil {
		t.Fatal(err)
	}
	profile := SuiteProfile{
		ID: "vs-test", Name: "VS Test", Publisher: "Microsoft Corporation", VersionPrefix: "11.",
		NameTokens: []string{"visual studio"}, InstallDirs: []string{install},
	}
	suites := buildSuiteInstallations(nil, []SuiteProfile{profile}, nil)
	if len(suites) != 1 {
		t.Fatalf("suites=%d, want 1 residual-pending row", len(suites))
	}
	suite := suites[0]
	if suite.State != SuiteRecoveryUninstalled {
		t.Fatalf("state=%v, want SuiteRecoveryUninstalled", suite.State)
	}
	if suite.CanRecover() {
		t.Fatal("residual-pending row must not be uninstallable")
	}
	if len(suite.InstallLocations) == 0 || filepath.Clean(suite.InstallLocations[0]) != filepath.Clean(install) {
		t.Fatalf("install locations=%v, want %s", suite.InstallLocations, install)
	}
}

func TestSuiteRowGoneWhenNoProductsAndNoEvidence(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	profile := SuiteProfile{
		ID: "vs-test", Name: "VS Test", Publisher: "Microsoft Corporation", VersionPrefix: "11.",
		NameTokens: []string{"visual studio"}, InstallDirs: []string{missing},
	}
	if suites := buildSuiteInstallations(nil, []SuiteProfile{profile}, nil); len(suites) != 0 {
		t.Fatalf("suites=%v, want none without products or evidence", suites)
	}
}

// Satellites are healthy generation-mates whose evidence never satisfies the
// core gate: SQL Compact tools carry "Visual Studio 2012" in the name but a
// 4.x version, NuGet/WCF tools the same, and PreEmptive ships under its own
// publisher. They are useless without the host IDE, so the suite must carry
// them out FIRST through the same verified MSI path — leaving them behind
// strands permanent garbage, while deleting their files as residuals would
// manufacture the broken installations this feature exists to eliminate.
func TestVisualStudio2012SuiteGroupsGenerationAndCuratedSatellites(t *testing.T) {
	satellite := func(code, name, version, publisher string) platform.MSIProduct {
		return platform.MSIProduct{
			ProductCode: code, ProductName: name, Version: version, Publisher: publisher,
			CachedPackagePresent: true, CachedPackageValid: true,
		}
	}
	products := []platform.MSIProduct{
		vsProduct("{MAIN}", "Microsoft Visual Studio Ultimate 2012", "11.0.50727", true),
		satellite("{SQLCTOOLS}", `用于 SQL Server Compact 4.0 的 Microsoft Visual Studio 2012 工具 SP1 简体中文版`, "4.0.8876.1", "Microsoft Corporation"),
		satellite("{NUGET}", "Microsoft NuGet - Visual Studio 2012", "2.0.30625.9003", "Microsoft Corporation"),
		satellite("{WCF}", "WCF Data Services Tools for Microsoft Visual Studio 2012", "5.0.50710.0", "Microsoft Corporation"),
		satellite("{WCFLP}", "WCF Data Services Tools for Visual Studio 11 CHS Language Pack", "5.0.50710.0", "Microsoft Corporation"),
		satellite("{PREEMPT}", "PreEmptive Analytics Visual Studio Components", "1.0.2180.1", "PreEmptive Solutions"),
		satellite("{PREEMPTLP}", "PreEmptive Analytics Client zh-Hans Language Pack", "1.0.2180.1", "PreEmptive Solutions"),
		// Counter-evidence, all real products from the reference machine:
		satellite("{EF2022}", "Entity Framework 6.5.0 Tools  for Visual Studio 2022", "6.5.0.0", "Microsoft Corporation"),
		satellite("{VSTO2010}", "Microsoft Visual Studio 2010 Tools for Office Runtime (x64)", "10.0.31130", "Microsoft Corporation"),
		satellite("{SQLCRUNTIME}", "Microsoft SQL Server Compact 4.0 SP1 x64 简体中文版", "4.0.8876.1", "Microsoft Corporation"),
		satellite("{WMI2022}", "Microsoft Visual Studio Setup WMI Provider", "3.12.2140.44225", "Microsoft Corporation"),
	}
	suites := BuildSuiteInstallations(products, nil)
	if len(suites) != 1 {
		t.Fatalf("suites=%d, want 1", len(suites))
	}
	suite := suites[0]
	roles := map[string]SuiteProductRole{}
	for _, product := range suite.Products {
		roles[product.Product.ProductCode] = product.Role
	}
	for _, code := range []string{"{SQLCTOOLS}", "{NUGET}", "{WCF}", "{WCFLP}", "{PREEMPT}", "{PREEMPTLP}"} {
		if roles[code] != SuiteProductSatellite {
			t.Errorf("%s role=%v, want satellite — generation-mates must ride with the suite", code, roles[code])
		}
	}
	for _, code := range []string{"{EF2022}", "{VSTO2010}", "{SQLCRUNTIME}", "{WMI2022}"} {
		if _, present := roles[code]; present {
			t.Errorf("%s wrongly grouped: shared runtimes and other generations must stay out", code)
		}
	}
	sequence := suite.RecoveryProducts()
	if len(sequence) == 0 || sequence[len(sequence)-1].Product.ProductCode != "{MAIN}" {
		codes := []string{}
		for _, product := range sequence {
			codes = append(codes, product.Product.ProductCode)
		}
		t.Fatalf("sequence=%v, satellites must run first and the suite core last", codes)
	}
	for _, product := range sequence[:len(sequence)-1] {
		if product.Role != SuiteProductSatellite {
			t.Fatalf("core product %s ordered before satellites", product.Product.ProductCode)
		}
	}
}

// A satellite that cannot be verified through the same MSI path still blocks
// the sequence with a typed error: silent skipping would re-create the very
// leftovers this design exists to prevent.
func TestSuiteRecoveryUninstallsSatellitesBeforeCore(t *testing.T) {
	runtime, fake := suiteRuntime(suiteProducts("{SAT}", "{CORE}"))
	app := suiteTestApp("{CORE}")
	app.Suite.Products = append([]SuiteProduct{
		{Order: 0, Role: SuiteProductSatellite, Product: platform.MSIProduct{ProductCode: "{SAT}", ProductName: "PSAT", CachedPackagePresent: true, CachedPackageValid: true}},
	}, app.Suite.Products...)
	if err := runSuiteRecoveryUninstaller(app, runtime); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.calls, []string{"{SAT}", "{CORE}"}) {
		t.Fatalf("calls=%v, satellites must uninstall before the suite core", fake.calls)
	}
}

// Satellites are independent products: one dead satellite must not block the
// healthy ones behind it, or nothing would ever progress. Deaths are recorded
// as typed evidence (which is what later opens the strip path) and the sequence
// continues; core failures still stop everything because of interdependency.
func TestSuiteRecoverySatelliteFailureRecordsEvidenceAndContinues(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QC_TEST_CONFIG_DIR", dir)
	runtime, fake := suiteRuntime(suiteProducts("{SATDEAD}", "{SATOK}", "{CORE}"))
	fake.failAt, fake.exit = "{SATDEAD}", 0x643
	app := suiteTestApp("{CORE}")
	app.Suite.Products = append([]SuiteProduct{
		{Order: 0, Role: SuiteProductSatellite, Product: platform.MSIProduct{ProductCode: "{SATDEAD}", ProductName: "PSATDEAD", CachedPackagePresent: true, CachedPackageValid: true}},
		{Order: 0, Role: SuiteProductSatellite, Product: platform.MSIProduct{ProductCode: "{SATOK}", ProductName: "PSATOK", CachedPackagePresent: true, CachedPackageValid: true}},
	}, app.Suite.Products...)
	err := runSuiteRecoveryUninstaller(app, runtime)
	var step *SuiteStepError
	if !errors.As(err, &step) {
		t.Fatalf("err=%v, want the first satellite failure reported", err)
	}
	if !slices.Equal(fake.calls, []string{"{SATDEAD}", "{SATOK}", "{CORE}"}) {
		t.Fatalf("calls=%v, healthy products behind a dead satellite must still run", fake.calls)
	}
	found := false
	for _, entry := range readDeadMSIEvidence(dir) {
		if entry.ProductCode == "{SATDEAD}" && entry.ExitCode == 0x643 {
			found = true
		}
	}
	if !found {
		t.Fatal("satellite death was not recorded as typed evidence")
	}
}

// A product with death evidence is beyond the official path: retrying the
// sequence must not waste minutes failing on it again — it waits for the
// strip path instead.
func TestSuiteRecoverySkipsProductsWithDeathEvidence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QC_TEST_CONFIG_DIR", dir)
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{
		SuiteID: "suite", ProductCode: "{SATDEAD}", ProductName: "PSATDEAD",
		Kind: "step", ExitCode: 0x643, Timestamp: time.Now().Format(time.RFC3339),
	})
	runtime, fake := suiteRuntime(suiteProducts("{SATDEAD}", "{CORE}"))
	fake.failAt, fake.exit = "{SATDEAD}", 0x643
	app := suiteTestApp("{CORE}")
	app.Suite.ID = "suite"
	app.Suite.Products = append([]SuiteProduct{
		{Order: 0, Role: SuiteProductSatellite, Product: platform.MSIProduct{ProductCode: "{SATDEAD}", ProductName: "PSATDEAD", CachedPackagePresent: true, CachedPackageValid: true}},
	}, app.Suite.Products...)
	if err := runSuiteRecoveryUninstaller(app, runtime); err != nil {
		t.Fatalf("err=%v, dead products must be skipped, not retried", err)
	}
	if !slices.Equal(fake.calls, []string{"{CORE}"}) {
		t.Fatalf("calls=%v, evidence-dead product must not be attempted again", fake.calls)
	}
}

// Core chain failures remain fatal: interdependent components must not
// continue past a failure into an inconsistent half-state.
func TestSuiteRecoveryCoreFailureStillStopsEverything(t *testing.T) {
	t.Setenv("QC_TEST_CONFIG_DIR", t.TempDir())
	runtime, fake := suiteRuntime(suiteProducts("{SAT}", "{COREA}", "{COREB}"))
	fake.failAt, fake.exit = "{COREA}", 5
	app := suiteTestApp("{COREA}", "{COREB}")
	app.Suite.Products = append([]SuiteProduct{
		{Order: 0, Role: SuiteProductSatellite, Product: platform.MSIProduct{ProductCode: "{SAT}", ProductName: "PSAT", CachedPackagePresent: true, CachedPackageValid: true}},
	}, app.Suite.Products...)
	err := runSuiteRecoveryUninstaller(app, runtime)
	var step *SuiteStepError
	if !errors.As(err, &step) {
		t.Fatalf("err=%v, want SuiteStepError", err)
	}
	if slices.Contains(fake.calls, "{COREB}") {
		t.Fatalf("core chain continued past failure: %v", fake.calls)
	}
}
