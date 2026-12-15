package residuals

import (
	"context"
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

func suitesWithProducts(suites []SuiteInstallation) []SuiteInstallation {
	out := make([]SuiteInstallation, 0, len(suites))
	for _, suite := range suites {
		if len(suite.Products) != 0 {
			out = append(out, suite)
		}
	}
	return out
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
	suites := suitesWithProducts(BuildSuiteInstallations(products, nil))
	if len(suites) != 2 {
		t.Fatalf("suites=%d, want separate 2012 and 2013 suites", len(suites))
	}
	var suite SuiteInstallation
	for _, candidate := range suites {
		if candidate.ID == "microsoft-visual-studio-2012" {
			suite = candidate
		}
	}
	if suite.ID == "" {
		t.Fatalf("missing VS2012 suite: %#v", suites)
	}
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

func TestVisualStudio2013And2015SuitesStayInSeparateGenerations(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{VS2013-MAIN}", "Microsoft Visual Studio Community 2013", "12.0.40660", true),
		vsProduct("{VS2013-DEVENV}", "Microsoft Visual Studio 2013 Devenv", "12.0.40660", true),
		vsProduct("{VS2015-MAIN}", "Microsoft Visual Studio Community 2015", "14.0.25420", true),
		vsProduct("{VS2015-DEVENV}", "Microsoft Visual Studio 2015 Devenv", "14.0.25420", true),
	}
	suites := suitesWithProducts(BuildSuiteInstallations(products, nil))
	if len(suites) != 2 {
		t.Fatalf("suites=%d, want VS2013 and VS2015", len(suites))
	}
	byID := map[string][]string{}
	for _, suite := range suites {
		for _, product := range suite.Products {
			byID[suite.ID] = append(byID[suite.ID], product.Product.ProductCode)
		}
	}
	if !slices.Equal(byID["microsoft-visual-studio-2013"], []string{"{VS2013-DEVENV}", "{VS2013-MAIN}"}) {
		t.Fatalf("VS2013 products=%v", byID["microsoft-visual-studio-2013"])
	}
	if !slices.Equal(byID["microsoft-visual-studio-2015"], []string{"{VS2015-DEVENV}", "{VS2015-MAIN}"}) {
		t.Fatalf("VS2015 products=%v", byID["microsoft-visual-studio-2015"])
	}
}

func TestModernVisualStudioDoesNotEnterLegacyMSISuiteRecovery(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{VS2022-IDE}", "Microsoft Visual Studio Community 2022", "17.14.37906", true),
		vsProduct("{SETUP-WMI}", "Microsoft Visual Studio Setup WMI Provider", "3.12.2140.44225", true),
		vsProduct("{SETUP-CONFIG}", "Microsoft Visual Studio Setup Configuration", "3.12.2140.44225", true),
	}
	if suites := suitesWithProducts(BuildSuiteInstallations(products, nil)); len(suites) != 0 {
		t.Fatalf("modern Visual Studio entered legacy MSI recovery: %#v", suites)
	}
}

func burnTestRecord(name, version, provider, cache string) platform.AppRecord {
	return platform.AppRecord{
		Name: name, Version: version, Publisher: "Microsoft Corporation", RegistryRoot: "HKLM",
		BundleProviderKey: &provider, BundleCachePath: &cache,
	}
}

func TestBurnDependencyEvidenceBuildsExactSuiteWhenBundleCacheMissing(t *testing.T) {
	bundle := "{BUNDLE}"
	missing := filepath.Join(t.TempDir(), "missing", "vs_community.exe")
	record := burnTestRecord("Microsoft Visual Studio Community 2013 with Update 5", "12.0.40629", bundle, missing)
	products := []platform.MSIProduct{
		vsProduct("{DEVENV}", "Microsoft Visual Studio 2013 Devenv", "12.0.21005", true),
		vsProduct("{FSHARP}", "Visual F# 3.1 VS", "12.0.21005", true),
		vsProduct("{VCRUNTIME}", "Microsoft Visual C++ 2013 x64 Minimum Runtime - 12.0.21005", "12.0.21005", true),
		vsProduct("{SHARED}", "Microsoft Team Foundation Server 2013 Update 5 Object Model (x64)", "12.0.40629", true),
	}
	providers := []platform.BurnDependencyProvider{
		{Key: "Microsoft.VS.devenv,v12", ProductCode: "{DEVENV}", Dependents: []string{bundle}, PerMachine: true},
		{Key: "Microsoft.VS.FSharpVS,v12", ProductCode: "{FSHARP}", Dependents: []string{bundle}, PerMachine: true},
		{Key: "runtime", ProductCode: "{VCRUNTIME}", Dependents: []string{bundle}, PerMachine: true},
		{Key: "tfs", ProductCode: "{SHARED}", Dependents: []string{bundle, "{OTHER-BUNDLE}"}, PerMachine: true},
		{Key: "duplicate", ProductCode: "{FSHARP}", Dependents: []string{bundle}, PerMachine: true},
		{Key: "not-installed", ProductCode: "{NOT-INSTALLED}", Dependents: []string{bundle}, PerMachine: true},
	}
	suites := suitesWithProducts(BuildSuiteInstallationsWithBundles(products, []platform.AppRecord{record}, providers, nil))
	if len(suites) != 1 {
		t.Fatalf("suites=%d, want exact burn suite", len(suites))
	}
	suite := suites[0]
	if suite.Evidence != SuiteEvidenceBurnDependencies || suite.BundleProviderKey != bundle {
		t.Fatalf("evidence=%v provider=%q", suite.Evidence, suite.BundleProviderKey)
	}
	if suite.Name != record.Name || suite.Version != record.Version {
		t.Fatalf("suite identity=%q %q, want bundle identity", suite.Name, suite.Version)
	}
	roles := map[string]SuiteProductRole{}
	for _, product := range suite.Products {
		roles[product.Product.ProductCode] = product.Role
	}
	want := map[string]SuiteProductRole{"{DEVENV}": SuiteProductCore, "{FSHARP}": SuiteProductCore, "{VCRUNTIME}": SuiteProductShared, "{SHARED}": SuiteProductShared}
	if len(roles) != len(want) {
		t.Fatalf("roles=%v, want %v", roles, want)
	}
	for code, role := range want {
		if roles[code] != role {
			t.Fatalf("role %s=%v, want %v (all roles %v)", code, roles[code], role, roles)
		}
	}
	if !suite.CanRecover() {
		t.Fatalf("exact suite is not recoverable: state=%v missing=%v", suite.State, suite.Missing)
	}
}

func TestBurnDependencyEvidenceMergesAliasesBeforeOwnershipDecision(t *testing.T) {
	products := []platform.MSIProduct{vsProduct("{ALIAS}", "Microsoft Visual Studio 2013 Component", "12.0.1", true)}
	providers := []platform.BurnDependencyProvider{
		{Key: "alias-a", ProductCode: "{ALIAS}", Dependents: []string{"{TARGET}"}, PerMachine: true},
		{Key: "alias-b", ProductCode: "{ALIAS}", Dependents: []string{"{OTHER}"}, PerMachine: true},
	}
	got := exactBurnSuiteProducts("{TARGET}", products, providers)
	if len(got) != 1 || got[0].Role != SuiteProductShared {
		t.Fatalf("roles=%v, want provider aliases merged and product shared", got)
	}
}

func TestBurnBundleIdentityRequiresMachineRegistration(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "missing.exe")
	user := burnTestRecord("Microsoft Visual Studio Community 2013", "12.0.40629", "{BUNDLE}", cache)
	user.RegistryRoot = "HKCU"
	products := []platform.MSIProduct{vsProduct("{CORE}", "Microsoft Visual Studio 2013 Devenv", "12.0.1", true)}
	providers := []platform.BurnDependencyProvider{{Key: "core", ProductCode: "{CORE}", Dependents: []string{"{BUNDLE}"}, PerMachine: true}}
	suites := suitesWithProducts(BuildSuiteInstallationsWithBundles(products, []platform.AppRecord{user}, providers, nil))
	for _, suite := range suites {
		if suite.Evidence == SuiteEvidenceBurnDependencies {
			t.Fatalf("HKCU registration granted machine Burn authority: %#v", suite)
		}
	}
}

func TestBurnHostSpecificSQLToolsAreNotSharedRuntime(t *testing.T) {
	if burnSharedProductName(`用于 SQL Server Compact 4.0 的 Microsoft Visual Studio 2012 工具 SP1 简体中文版`) {
		t.Fatal("Visual Studio SQL Compact tools misclassified as shared runtime")
	}
	if !burnSharedProductName("Microsoft SQL Server Compact 4.0 SP1 x64") {
		t.Fatal("SQL Compact runtime itself must stay protected as shared")
	}
}

func TestOrphanedSatelliteGateIgnoresSharedMSI(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{VS-SHARED}", "Microsoft Visual Studio 2013 Devenv", "12.0.40629", true),
	}
	if suiteOrphanedSatellitePresent(products, "microsoft-visual-studio-2013") {
		t.Fatal("core-looking MSI outside an orphaned satellite row must not block suite residual cleanup")
	}
	products = append(products, vsProduct("{SAT}", "Microsoft NuGet - Visual Studio 2013", "2.0.0", true))
	if !suiteOrphanedSatellitePresent(products, "microsoft-visual-studio-2013") {
		t.Fatal("orphaned satellite must block suite residual cleanup")
	}
}

func TestOrphanedSatelliteGateStillAppliesBesideRecoveredSuiteProducts(t *testing.T) {
	suite := &SuiteInstallation{ID: "microsoft-visual-studio-2013", Products: []SuiteProduct{{Product: vsProduct("{OLD-CORE}", "Microsoft Visual Studio 2013 Devenv", "12.0.1", true), Role: SuiteProductCore}}}
	products := []platform.MSIProduct{vsProduct("{SAT}", "Microsoft NuGet - Visual Studio 2013", "2.0.0", true)}
	if !suiteOrphanedSatelliteGateNeeded(suite, products) {
		t.Fatal("satellite outside the recovered Burn chain must still block file deletion")
	}
}

func TestOrphanedSatelliteGateExcludesExactSharedProducts(t *testing.T) {
	suite := &SuiteInstallation{ID: "microsoft-visual-studio-2013", Products: []SuiteProduct{{Product: vsProduct("{SAT-SHARED}", "Microsoft NuGet - Visual Studio 2013", "2.0.0", true), Role: SuiteProductShared}}}
	products := []platform.MSIProduct{vsProduct("{SAT-SHARED}", "Microsoft NuGet - Visual Studio 2013", "2.0.0", true)}
	if suiteOrphanedSatelliteGateNeeded(suite, products) {
		t.Fatal("exact shared product must not freeze unrelated suite residual cleanup")
	}
}

func TestSuiteResidualCleanupIgnoresSharedProducts(t *testing.T) {
	suite := &SuiteInstallation{Products: []SuiteProduct{
		{Product: vsProduct("{SHARED}", "shared", "1", true), Role: SuiteProductShared},
		{Product: vsProduct("{CORE}", "core", "1", true), Role: SuiteProductCore},
	}}
	installed := func(code string) bool { return code == "{SHARED}" }
	if SuiteResidualCleanupBlocked(suite, installed) {
		t.Fatal("shared runtime blocked unrelated residual cleanup")
	}
	installed = func(code string) bool { return code == "{CORE}" }
	if !SuiteResidualCleanupBlocked(suite, installed) {
		t.Fatal("remaining core product must block residual cleanup")
	}
}

func TestHealthyBurnBundleKeepsOfficialUninstallerInsteadOfSuite(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "vs_community.exe")
	if err := os.WriteFile(cache, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	record := burnTestRecord("Microsoft Visual Studio Community 2013 with Update 5", "12.0.40629", "{BUNDLE}", cache)
	products := []platform.MSIProduct{vsProduct("{DEVENV}", "Microsoft Visual Studio 2013 Devenv", "12.0.21005", true)}
	providers := []platform.BurnDependencyProvider{{Key: "Microsoft.VS.devenv,v12", ProductCode: "{DEVENV}", Dependents: []string{"{BUNDLE}"}, PerMachine: true}}
	if suites := suitesWithProducts(BuildSuiteInstallationsWithBundles(products, []platform.AppRecord{record}, providers, nil)); len(suites) != 0 {
		t.Fatalf("healthy bundle duplicated as recovery suite: %#v", suites)
	}
}

func TestBurnDependencyCoverageHidesOnlyOwnedImplementationMSIs(t *testing.T) {
	bundle := "{BUNDLE}"
	cache := filepath.Join(t.TempDir(), "missing", "vs_community.exe")
	records := []platform.AppRecord{burnTestRecord("Microsoft Visual Studio Community 2013 with Update 5", "12.0.40629", bundle, cache)}
	providers := []platform.BurnDependencyProvider{
		{Key: "core", ProductCode: "{CORE}", DisplayName: "Microsoft Visual Studio 2013 Devenv", Dependents: []string{bundle}, PerMachine: true},
		{Key: "shared-ref", ProductCode: "{SHARED-REF}", DisplayName: "Microsoft Visual Studio 2013 Tool", Dependents: []string{bundle, "{OTHER}"}, PerMachine: true},
		{Key: "runtime", ProductCode: "{RUNTIME}", DisplayName: "Microsoft Visual C++ 2013 x64 Minimum Runtime", Dependents: []string{bundle}, PerMachine: true},
		{Key: "other", ProductCode: "{OTHER-PRODUCT}", DisplayName: "Microsoft Visual Studio 2013 Other", Dependents: []string{"{OTHER}"}, PerMachine: true},
		{Key: "user-scope", ProductCode: "{USER-SCOPE}", DisplayName: "Microsoft Visual Studio 2013 User Claim", Dependents: []string{bundle}},
	}
	var products []platform.MSIProduct
	for _, p := range providers {
		products = append(products, platform.MSIProduct{ProductCode: p.ProductCode, ProductName: p.DisplayName})
	}
	covered := burnOwnedProductCoverage(records, products, providers)
	if !covered["{CORE}"] {
		t.Fatalf("owned implementation product not covered: %v", covered)
	}
	for _, code := range []string{"{SHARED-REF}", "{RUNTIME}", "{OTHER-PRODUCT}", "{USER-SCOPE}"} {
		if covered[code] {
			t.Fatalf("shared/unrelated product %s covered: %v", code, covered)
		}
	}
}

func TestVisualStudioSatellitesWithoutCoreDoNotCreateSuite(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{VSSDK12}", "Visual Studio 2012 Verification SDK", "12.0.40629", true),
		vsProduct("{VSSDK14}", "Visual Studio 2012 Verification SDK", "14.0.25420", true),
	}
	if suites := suitesWithProducts(BuildSuiteInstallations(products, nil)); len(suites) != 0 {
		t.Fatalf("satellite-only evidence created host recovery suite: %#v", suites)
	}
}

func TestVisualStudioGenerationRejectsForeignYearProducts(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{MAIN}", "Microsoft Visual Studio Community 2013", "12.0.40629", true),
		vsProduct("{RV}", "Microsoft Report Viewer Add-On for Visual Studio 2013", "11.1.3442.2", true),
	}
	suites := suitesWithProducts(BuildSuiteInstallations(products, nil))
	if len(suites) != 1 || suites[0].ID != "microsoft-visual-studio-2013" {
		t.Fatalf("VS2013 report viewer ownership wrong: %#v", suites)
	}
	if suites[0].Products[0].Role != SuiteProductSatellite {
		t.Fatalf("report viewer role=%v, want satellite", suites[0].Products[0].Role)
	}
}

func TestVisualStudio2012SuiteIncompleteWhenAnyCacheInvalid(t *testing.T) {
	products := []platform.MSIProduct{
		vsProduct("{MAIN}", "Microsoft Visual Studio Ultimate 2012", "11.0.50727", true),
		vsProduct("{CORE}", "Microsoft Visual Studio 2012 Devenv", "11.0.50727", false),
	}
	suites := suitesWithProducts(BuildSuiteInstallations(products, nil))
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
	suites := suitesWithProducts(BuildSuiteInstallations(products, nil))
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

func TestSuiteFallbackExcludesSharedRuntime(t *testing.T) {
	profile := builtInSuiteProfiles()[0]
	shared := vsProduct("{SHARED}", "Microsoft .NET Framework Multi-Targeting Pack for Visual Studio 2012", "11.0", true)
	core := vsProduct("{CORE}", "Microsoft Visual Studio 2012 Devenv", "11.0", true)
	products := profileSuiteProducts(profile, []platform.MSIProduct{core, shared}, nil)
	if len(products) != 1 || products[0].Product.ProductCode != core.ProductCode || suiteProfileClaims(profile, shared) {
		t.Fatal("shared runtime claimed by fallback recovery or registration strip")
	}
}
func TestBurnInventoryCoverageMergesProviderAliases(t *testing.T) {
	bundle := burnTestRecord("Microsoft Visual Studio Community 2013", "12.0", "{BUNDLE}", "missing.exe")
	providers := []platform.BurnDependencyProvider{
		{ProductCode: "{ALIAS}", Dependents: []string{"{BUNDLE}"}, PerMachine: true},
		{ProductCode: "{alias}", Dependents: []string{"{OTHER}"}, PerMachine: true},
	}
	if burnOwnedProductCoverage([]platform.AppRecord{bundle}, []platform.MSIProduct{{ProductCode: "{ALIAS}"}}, providers)["{ALIAS}"] {
		t.Fatal("independently registered shared product hidden")
	}
}
func TestSuiteCleanupRequiresCompleteMSIInventory(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	suite := &SuiteInstallation{ID: "microsoft-visual-studio-2012"}
	if !SuiteOrphanedSatelliteRegistered(ctx, suite) || !SuiteFamilyProductsRegistered(ctx, suite.ID) {
		t.Fatal("interrupted inventory treated as confirmed family absence")
	}
}
