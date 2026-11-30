package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type SuiteRecoveryState uint8

const (
	SuiteRecoveryUnsupported SuiteRecoveryState = iota
	SuiteRecoveryMSICache
	SuiteRecoveryIncomplete
	// SuiteRecoveryUninstalled marks a suite whose products are all gone while
	// install evidence remains: the row exists only so residual scanning can
	// still be triggered; it is never uninstallable again.
	SuiteRecoveryUninstalled
)

func (s SuiteRecoveryState) Recoverable() bool { return s == SuiteRecoveryMSICache }

type SuiteProductRole uint8

const (
	SuiteProductCore SuiteProductRole = iota
	SuiteProductShared
	// SuiteProductSatellite marks healthy generation-mates. They uninstall
	// first through the same verified MSI path; they never need recovery.
	SuiteProductSatellite
)

type SuiteEvidence uint8

const (
	SuiteEvidenceProfile SuiteEvidence = iota
	SuiteEvidenceBurnDependencies
)

type SuiteProduct struct {
	Product platform.MSIProduct
	Role    SuiteProductRole
	Order   int
}

type SuiteInstallation struct {
	ID, Name, Version, Publisher string
	Products                     []SuiteProduct
	State                        SuiteRecoveryState
	InstallLocations             []string
	Missing                      []string
	Evidence                     SuiteEvidence
	BundleProviderKey            string
}

func (s SuiteInstallation) RecoveryProducts() []SuiteProduct {
	out := make([]SuiteProduct, 0, len(s.Products))
	for _, role := range []SuiteProductRole{SuiteProductSatellite, SuiteProductCore} {
		for _, product := range s.Products {
			if product.Role == role {
				out = append(out, product)
			}
		}
	}
	return out
}

func (s SuiteInstallation) CanRecover() bool {
	return s.State.Recoverable() && len(s.RecoveryProducts()) > 0
}

// SuiteProfile is a small, reviewed vendor profile. It controls grouping and
// orchestration only; Windows Installer remains the authority for uninstalling
// each exact product code.
type SuiteProfile struct {
	ID, Name, Publisher, VersionPrefix string
	NameTokens                         []string
	GenerationTokens                   []string
	Satellites                         []SuiteSatelliteRule
	InstallDirs                        []string
	IconRelative                       string
}

type SuiteSatelliteRule struct {
	Publisher  string
	NameTokens []string
}

func builtInSuiteProfiles() []SuiteProfile {
	return visualStudioLegacyMSIProfiles()
}

// visualStudioLegacyMSIProfiles is the audited legacy Burn/MSI matrix. Visual
// Studio 2017 and later intentionally have no profile here: their IDE is owned
// by the modern Visual Studio Installer engine, while the only generation-
// independent MSI products left behind are shared setup support components.
func visualStudioLegacyMSIProfiles() []SuiteProfile {
	generations := []struct {
		year, versionPrefix, internalVersion string
	}{
		{year: "2012", versionPrefix: "11.", internalVersion: "11.0"},
		{year: "2013", versionPrefix: "12.", internalVersion: "12.0"},
		{year: "2015", versionPrefix: "14.", internalVersion: "14.0"},
	}
	profiles := make([]SuiteProfile, 0, len(generations))
	for _, generation := range generations {
		var satellites []SuiteSatelliteRule
		if generation.year == "2012" {
			satellites = []SuiteSatelliteRule{{Publisher: "PreEmptive Solutions", NameTokens: []string{"preemptive analytics"}}}
		}
		profiles = append(profiles, SuiteProfile{
			ID: "microsoft-visual-studio-" + generation.year, Name: "Microsoft Visual Studio " + generation.year,
			Publisher: "Microsoft Corporation", VersionPrefix: generation.versionPrefix,
			NameTokens:       []string{"visual studio", "team foundation server"},
			GenerationTokens: []string{"visual studio " + generation.year, "visual studio " + strings.TrimSuffix(generation.internalVersion, ".0")},
			Satellites:       satellites,
			InstallDirs: []string{
				`C:\Program Files (x86)\Microsoft Visual Studio ` + generation.internalVersion,
				`C:\Program Files\Microsoft Visual Studio ` + generation.internalVersion,
			},
			IconRelative: `Common7\IDE\devenv.exe`,
		})
	}
	return profiles
}

func suiteProfileMatchesFields(profile SuiteProfile, name, version, publisher string) bool {
	if !strings.EqualFold(strings.TrimSpace(publisher), profile.Publisher) {
		return false
	}
	if profile.VersionPrefix != "" && !strings.HasPrefix(version, profile.VersionPrefix) {
		return false
	}
	if suiteNameMentionsOtherGeneration(profile, name) {
		return false
	}
	lowerName := asciiLower(name)
	return slices.ContainsFunc(profile.NameTokens, func(token string) bool { return strings.Contains(lowerName, token) })
}

func suiteNameMentionsOtherGeneration(profile SuiteProfile, name string) bool {
	profileYear := strings.TrimPrefix(profile.ID, "microsoft-visual-studio-")
	for _, field := range strings.FieldsFunc(name, func(r rune) bool { return r < '0' || r > '9' && r < 'A' || r > 'Z' && r < 'a' || r > 'z' }) {
		if len(field) == 4 && field >= "2010" && field <= "2026" && field != profileYear {
			return true
		}
	}
	return false
}

func suiteProfileMatches(profile SuiteProfile, product platform.MSIProduct) bool {
	return suiteProfileMatchesFields(profile, product.ProductName, product.Version, product.Publisher)
}

func suiteSatelliteMatches(profile SuiteProfile, product platform.MSIProduct) bool {
	name := asciiLower(product.ProductName)
	if strings.EqualFold(strings.TrimSpace(product.Publisher), profile.Publisher) &&
		slices.ContainsFunc(profile.GenerationTokens, func(token string) bool { return strings.Contains(name, token) }) {
		return true
	}
	return slices.ContainsFunc(profile.Satellites, func(rule SuiteSatelliteRule) bool {
		return strings.EqualFold(strings.TrimSpace(product.Publisher), rule.Publisher) &&
			slices.ContainsFunc(rule.NameTokens, func(token string) bool { return strings.Contains(name, token) })
	})
}

func suiteProfileClaims(profile SuiteProfile, product platform.MSIProduct) bool {
	return suiteProfileMatches(profile, product) || suiteSatelliteMatches(profile, product)
}

func suiteOrder(product platform.MSIProduct) int {
	name := asciiLower(product.ProductName)
	switch {
	case strings.Contains(name, "language pack") || strings.Contains(name, "resources") || strings.Contains(name, "资源") || strings.Contains(name, "简体中文") || strings.Contains(name, "lp"):
		return 10
	case strings.Contains(name, "report viewer") || strings.Contains(name, "entity framework") || strings.Contains(name, "team foundation server") || strings.Contains(name, "tools"):
		return 20
	case strings.Contains(name, "intellitrace") || strings.Contains(name, "performance") || strings.Contains(name, "xaml") || strings.Contains(name, "designer"):
		return 30
	case strings.Contains(name, "ultimate") || strings.Contains(name, "professional") || strings.Contains(name, "premium") || strings.Contains(name, "community") || strings.Contains(name, "enterprise"):
		return 80
	case strings.Contains(name, "prerequisites"):
		return 90
	default:
		return 50
	}
}

func profileSuiteProducts(profile SuiteProfile, products []platform.MSIProduct, exclude map[string]bool) []SuiteProduct {
	var out []SuiteProduct
	hasCore := false
	for _, product := range products {
		if exclude[strings.ToUpper(product.ProductCode)] {
			continue
		}
		role := SuiteProductShared
		order := suiteOrder(product)
		switch {
		case suiteProfileMatches(profile, product):
			role = SuiteProductCore
			hasCore = true
		case suiteSatelliteMatches(profile, product):
			role = SuiteProductSatellite
			order = 0
		default:
			continue
		}
		out = append(out, SuiteProduct{Product: product, Role: role, Order: order})
	}
	if !hasCore {
		return nil
	}
	return out
}

func bundleRecordForProfile(profile SuiteProfile, records []platform.AppRecord) (platform.AppRecord, bool) {
	for _, record := range records {
		if record.BundleProviderKey == nil || record.BundleCachePath == nil {
			continue
		}
		if record.RegistryRoot != "HKLM" && record.RegistryRoot != "HKLM32" {
			continue
		}
		if suiteProfileMatchesFields(profile, record.Name, record.Version, record.Publisher) {
			return record, true
		}
	}
	return platform.AppRecord{}, false
}

func burnBundleCacheUsable(record platform.AppRecord, fileExists func(string) bool) bool {
	if record.BundleCachePath == nil {
		return false
	}
	return fileExists(strings.TrimSpace(*record.BundleCachePath))
}

func burnDependsOn(provider platform.BurnDependencyProvider, bundleProviderKey string) bool {
	return slices.ContainsFunc(provider.Dependents, func(dependent string) bool { return strings.EqualFold(dependent, bundleProviderKey) })
}

func burnSharedProductName(name string) bool {
	lower := asciiLower(name)
	if strings.Contains(lower, "visual c++") && strings.Contains(lower, "runtime") {
		return true
	}
	visualStudioTool := strings.Contains(lower, "visual studio") || strings.Contains(lower, "tools for visual studio")
	sqlShared := strings.Contains(lower, "sql server") && !visualStudioTool
	return strings.Contains(lower, ".net framework") || sqlShared || strings.Contains(lower, "portable library") || strings.Contains(lower, "multi-targeting pack")
}

func exactBurnSuiteProducts(bundleProviderKey string, products []platform.MSIProduct, providers []platform.BurnDependencyProvider) []SuiteProduct {
	byCode := make(map[string]platform.MSIProduct, len(products))
	for _, product := range products {
		byCode[strings.ToUpper(product.ProductCode)] = product
	}
	dependentsByCode := map[string][]string{}
	claimedByTarget := map[string]bool{}
	for _, provider := range providers {
		if !provider.PerMachine {
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(provider.ProductCode))
		if code == "" || strings.EqualFold(code, bundleProviderKey) {
			continue
		}
		if _, installed := byCode[code]; !installed {
			continue
		}
		if burnDependsOn(provider, bundleProviderKey) {
			claimedByTarget[code] = true
		}
		for _, dependent := range provider.Dependents {
			if !slices.ContainsFunc(dependentsByCode[code], func(existing string) bool { return strings.EqualFold(existing, dependent) }) {
				dependentsByCode[code] = append(dependentsByCode[code], dependent)
			}
		}
	}
	out := make([]SuiteProduct, 0, len(claimedByTarget))
	for code, dependents := range dependentsByCode {
		if !claimedByTarget[code] {
			continue
		}
		product := byCode[code]
		shared := burnSharedProductName(product.ProductName)
		for _, dependent := range dependents {
			if !strings.EqualFold(dependent, bundleProviderKey) {
				shared = true
				break
			}
		}
		role := SuiteProductCore
		if shared {
			role = SuiteProductShared
		}
		out = append(out, SuiteProduct{Product: product, Role: role, Order: suiteOrder(product)})
	}
	return out
}

func sortSuiteProducts(products []SuiteProduct) {
	slices.SortFunc(products, func(a, b SuiteProduct) int {
		if a.Order != b.Order {
			return a.Order - b.Order
		}
		return strings.Compare(asciiLower(a.Product.ProductName), asciiLower(b.Product.ProductName))
	})
}

func finishSuiteInstallation(profile SuiteProfile, suite *SuiteInstallation, dirExists func(string) bool) {
	sortSuiteProducts(suite.Products)
	for _, product := range suite.Products {
		if product.Role != SuiteProductCore {
			continue
		}
		if suite.Evidence != SuiteEvidenceBurnDependencies && (suite.Version == "" || product.Product.Version > suite.Version) {
			suite.Version = product.Product.Version
		}
		if product.Product.InstallLocation != "" && dirExists(product.Product.InstallLocation) && !slices.Contains(suite.InstallLocations, product.Product.InstallLocation) {
			suite.InstallLocations = append(suite.InstallLocations, product.Product.InstallLocation)
		}
	}
	for _, dir := range profile.InstallDirs {
		if dirExists(dir) && !slices.Contains(suite.InstallLocations, dir) {
			suite.InstallLocations = append(suite.InstallLocations, dir)
		}
	}
	actionable := suite.RecoveryProducts()
	missing := []string{}
	valid := len(actionable) > 0
	for _, product := range actionable {
		if !product.Product.CachedPackagePresent || !product.Product.CachedPackageValid {
			valid = false
			missing = append(missing, product.Product.ProductName+" ("+product.Product.ProductCode+")")
		}
	}
	suite.Missing = missing
	if valid {
		suite.State = SuiteRecoveryMSICache
	} else {
		suite.State = SuiteRecoveryIncomplete
	}
}

// BuildSuiteInstallations groups MSI facts through reviewed profiles. Matching
// never grants file deletion authority by itself; it only decides which exact
// MSI product codes may be orchestrated together.
func BuildSuiteInstallations(products []platform.MSIProduct, fileExists func(string) bool) []SuiteInstallation {
	return BuildSuiteInstallationsWithBundles(products, nil, nil, fileExists)
}

// BuildSuiteInstallationsWithBundles prefers exact WiX Burn dependency evidence
// when the bundle cache is missing. A healthy cached bundle keeps its official
// uninstaller and is not duplicated as a recovery suite.
func buildSuiteInstallations(products []platform.MSIProduct, profiles []SuiteProfile, fileExists func(string) bool) []SuiteInstallation {
	return buildSuiteInstallationsWithBundles(products, nil, nil, profiles, fileExists)
}

// BuildSuiteInstallationsWithBundles prefers exact WiX Burn dependency evidence
// when the bundle cache is missing. A healthy cached bundle keeps its official
// uninstaller and is not duplicated as a recovery suite.
func BuildSuiteInstallationsWithBundles(products []platform.MSIProduct, records []platform.AppRecord, providers []platform.BurnDependencyProvider, fileExists func(string) bool) []SuiteInstallation {
	return buildSuiteInstallationsWithBundles(products, records, providers, builtInSuiteProfiles(), fileExists)
}

func buildSuiteInstallationsWithBundles(products []platform.MSIProduct, records []platform.AppRecord, providers []platform.BurnDependencyProvider, profiles []SuiteProfile, fileExists func(string) bool) []SuiteInstallation {
	if fileExists == nil {
		fileExists = func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.Mode().IsRegular()
		}
	}
	dirExists := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.IsDir()
	}
	exactClaimed := map[string]bool{}
	for _, profile := range profiles {
		bundle, hasBundle := bundleRecordForProfile(profile, records)
		if !hasBundle || bundle.BundleProviderKey == nil {
			continue
		}
		for _, product := range exactBurnSuiteProducts(strings.TrimSpace(*bundle.BundleProviderKey), products, providers) {
			exactClaimed[strings.ToUpper(product.Product.ProductCode)] = true
		}
	}
	var suites []SuiteInstallation
	for _, profile := range profiles {
		bundle, hasBundle := bundleRecordForProfile(profile, records)
		if hasBundle && burnBundleCacheUsable(bundle, fileExists) {
			continue
		}
		suite := SuiteInstallation{ID: profile.ID, Name: profile.Name, Publisher: profile.Publisher, State: SuiteRecoveryUnsupported, Evidence: SuiteEvidenceProfile}
		if hasBundle {
			suite.Name, suite.Version = bundle.Name, bundle.Version
			suite.BundleProviderKey = strings.TrimSpace(*bundle.BundleProviderKey)
			suite.Products = exactBurnSuiteProducts(suite.BundleProviderKey, products, providers)
			if len(suite.Products) != 0 {
				suite.Evidence = SuiteEvidenceBurnDependencies
			}
		}
		if len(suite.Products) == 0 {
			suite.Products = profileSuiteProducts(profile, products, exactClaimed)
		}
		if len(suite.Products) == 0 {
			for _, dir := range profile.InstallDirs {
				if dirExists(dir) && !slices.Contains(suite.InstallLocations, dir) {
					suite.InstallLocations = append(suite.InstallLocations, dir)
				}
			}
			if len(suite.InstallLocations) == 0 {
				continue
			}
			suite.State = SuiteRecoveryUninstalled
			suites = append(suites, suite)
			continue
		}
		finishSuiteInstallation(profile, &suite, dirExists)
		suites = append(suites, suite)
	}
	return suites
}

// SuiteResidualCleanupBlocked reports whether an uninstallable suite member
// remains registered. Shared products deliberately do not block cleanup: they
// are independent machine components that recovery must leave installed.
func SuiteResidualCleanupBlocked(suite *SuiteInstallation, installed func(string) bool) bool {
	if suite == nil || installed == nil {
		return true
	}
	for _, product := range suite.Products {
		if product.Role == SuiteProductShared {
			continue
		}
		if installed(product.Product.ProductCode) {
			return true
		}
	}
	return false
}

func appFromSuite(suite SuiteInstallation) InstalledApp {
	copySuite := suite
	app := InstalledApp{
		ID: "suite:" + suite.ID, Name: suite.Name, Version: suite.Version, Publisher: suite.Publisher,
		RegistryRoot: AppSystem, Suite: &copySuite,
	}
	if len(suite.InstallLocations) > 0 {
		location := suite.InstallLocations[0]
		app.InstallLocation = &location
		for _, profile := range builtInSuiteProfiles() {
			if profile.ID != suite.ID || profile.IconRelative == "" {
				continue
			}
			icon := filepath.Join(location, filepath.FromSlash(profile.IconRelative))
			if info, err := os.Stat(icon); err == nil && info.Mode().IsRegular() {
				app.DisplayIcon = &icon
			}
		}
	}
	return app
}

func SuiteApps(products []platform.MSIProduct, records []platform.AppRecord, providers []platform.BurnDependencyProvider) []InstalledApp {
	exactCandidates := map[string]bool{}
	fileExists := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	for _, profile := range builtInSuiteProfiles() {
		bundle, ok := bundleRecordForProfile(profile, records)
		if !ok || bundle.BundleProviderKey == nil || burnBundleCacheUsable(bundle, fileExists) {
			continue
		}
		for _, provider := range providers {
			if provider.PerMachine && burnDependsOn(provider, *bundle.BundleProviderKey) && provider.ProductCode != "" {
				exactCandidates[strings.ToUpper(provider.ProductCode)] = true
			}
		}
	}
	for i, product := range products {
		profileMatch := slices.ContainsFunc(builtInSuiteProfiles(), func(profile SuiteProfile) bool { return suiteProfileClaims(profile, product) })
		if profileMatch || exactCandidates[strings.ToUpper(product.ProductCode)] {
			products[i] = platform.ValidateMSIProduct(product)
		}
	}
	suites := BuildSuiteInstallationsWithBundles(products, records, providers, nil)
	apps := make([]InstalledApp, 0, len(suites))
	for _, suite := range suites {
		apps = append(apps, appFromSuite(suite))
	}
	return apps
}

func burnOwnedProductCode(provider platform.BurnDependencyProvider, bundleProviderKey string) (string, bool) {
	code := strings.ToUpper(strings.TrimSpace(provider.ProductCode))
	if code == "" || strings.EqualFold(code, bundleProviderKey) || burnSharedProductName(provider.DisplayName) {
		return "", false
	}
	for _, dependent := range provider.Dependents {
		if !strings.EqualFold(dependent, bundleProviderKey) {
			return "", false
		}
	}
	return code, burnDependsOn(provider, bundleProviderKey)
}

func burnOwnedProductCoverage(records []platform.AppRecord, providers []platform.BurnDependencyProvider) map[string]bool {
	covered := map[string]bool{}
	for _, profile := range builtInSuiteProfiles() {
		bundle, ok := bundleRecordForProfile(profile, records)
		if !ok || bundle.BundleProviderKey == nil {
			continue
		}
		bundleKey := strings.TrimSpace(*bundle.BundleProviderKey)
		for _, provider := range providers {
			if !provider.PerMachine {
				continue
			}
			if code, owned := burnOwnedProductCode(provider, bundleKey); owned {
				covered[code] = true
			}
		}
	}
	return covered
}

func burnBundleCoveredBySuite(record platform.AppRecord, suites []InstalledApp) bool {
	if record.BundleProviderKey == nil {
		return false
	}
	for _, app := range suites {
		if app.Suite == nil {
			continue
		}
		if app.Suite.BundleProviderKey != "" && strings.EqualFold(app.Suite.BundleProviderKey, *record.BundleProviderKey) {
			return true
		}
	}
	return false
}

func suiteOrphanedSatellitePresent(products []platform.MSIProduct, suiteID string) bool {
	for _, profile := range builtInSuiteProfiles() {
		if profile.ID != suiteID {
			continue
		}
		return slices.ContainsFunc(products, func(product platform.MSIProduct) bool {
			return suiteSatelliteMatches(profile, product) && !suiteProfileMatches(profile, product) && !burnSharedProductName(product.ProductName)
		})
	}
	return false
}

// SuiteOrphanedSatelliteRegistered is the hard disposal gate for productless
// suite rows. It deliberately ignores shared MSIs: retained shared runtimes are
// independent machine components and must not freeze unrelated suite leftovers.
func suiteOrphanedSatelliteGateNeeded(suite *SuiteInstallation, products []platform.MSIProduct) bool {
	if suite == nil {
		return false
	}
	shared := map[string]bool{}
	for _, product := range suite.Products {
		if product.Role == SuiteProductShared {
			shared[strings.ToUpper(product.Product.ProductCode)] = true
		}
	}
	actionable := make([]platform.MSIProduct, 0, len(products))
	for _, product := range products {
		if !shared[strings.ToUpper(product.ProductCode)] {
			actionable = append(actionable, product)
		}
	}
	return suiteOrphanedSatellitePresent(actionable, suite.ID)
}

func SuiteOrphanedSatelliteRegistered(ctx context.Context, suite *SuiteInstallation) bool {
	return suiteOrphanedSatelliteGateNeeded(suite, platform.ReadMSIProducts(ctx))
}

// SuiteFamilyProductsRegistered reports whether any product the suite profile
// claims — core or satellite — is still registered with Windows Installer.
// Residual scanning and disposal use it as the ownership gate for the install tree.
func SuiteFamilyProductsRegistered(ctx context.Context, suiteID string) bool {
	for _, profile := range builtInSuiteProfiles() {
		if profile.ID != suiteID {
			continue
		}
		return slices.ContainsFunc(platform.ReadMSIProducts(ctx), func(product platform.MSIProduct) bool {
			return suiteProfileClaims(profile, product)
		})
	}
	return false
}
