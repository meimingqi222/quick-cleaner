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
	// SuiteProductSatellite marks healthy generation-mates (integration tooling
	// that is useless without the host IDE). They uninstall first through the
	// same verified MSI path; they never need recovery because they are not
	// broken — they only need inclusion.
	SuiteProductSatellite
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
}

// RecoveryProducts is the full orchestrated sequence: satellites first
// (plugins leave before their host), then the core in dependency order.
// Satellites ride the same verified MSI path — they are healthy, but they
// were Burn-chained into the suite installer, so they need the exact same
// IGNOREDEPENDENCIES treatment.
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
	// GenerationTokens evidence suite membership through the product name
	// itself ("visual studio 2012", "visual studio 11") when the version
	// number belongs to the satellite's own lineage (SQL Compact tools carry
	// 4.x, NuGet 2.x). Tokens must be generation-specific: "visual studio
	// 2012" never matches the 2013/2022 generations as a substring.
	GenerationTokens []string
	// Satellites cover integration tooling published outside the suite
	// publisher (PreEmptive ships under "PreEmptive Solutions"). Every rule
	// is a reviewed judgement that the product is useless without the host;
	// shared runtimes must never appear here.
	Satellites   []SuiteSatelliteRule
	InstallDirs  []string
	IconRelative string
}

type SuiteSatelliteRule struct {
	Publisher  string
	NameTokens []string
}

func builtInSuiteProfiles() []SuiteProfile {
	return []SuiteProfile{{
		ID: "microsoft-visual-studio-2012", Name: "Microsoft Visual Studio 2012",
		Publisher: "Microsoft Corporation", VersionPrefix: "11.",
		NameTokens:       []string{"visual studio", "team foundation server"},
		GenerationTokens: []string{"visual studio 2012", "visual studio 11"},
		Satellites: []SuiteSatelliteRule{
			{Publisher: "PreEmptive Solutions", NameTokens: []string{"preemptive analytics"}},
		},
		InstallDirs: []string{
			`C:\Program Files (x86)\Microsoft Visual Studio 11.0`,
			`C:\Program Files\Microsoft Visual Studio 11.0`,
		},
		IconRelative: `Common7\IDE\devenv.exe`,
	}}
}

func suiteProfileMatches(profile SuiteProfile, product platform.MSIProduct) bool {
	if !strings.EqualFold(strings.TrimSpace(product.Publisher), profile.Publisher) {
		return false
	}
	if profile.VersionPrefix != "" && !strings.HasPrefix(product.Version, profile.VersionPrefix) {
		return false
	}
	name := asciiLower(product.ProductName)
	return slices.ContainsFunc(profile.NameTokens, func(token string) bool { return strings.Contains(name, token) })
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

// suiteProfileClaims reports any membership — core or satellite — so ARP
// rows for absorbed products never surface as standalone apps.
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
	case strings.Contains(name, "ultimate") || strings.Contains(name, "professional") || strings.Contains(name, "premium"):
		return 80
	case strings.Contains(name, "prerequisites"):
		return 90
	default:
		return 50
	}
}

// BuildSuiteInstallations groups MSI facts through reviewed profiles. Matching
// never grants file deletion authority by itself; it only decides which exact
// MSI product codes may be orchestrated together.
func BuildSuiteInstallations(products []platform.MSIProduct, fileExists func(string) bool) []SuiteInstallation {
	return buildSuiteInstallations(products, builtInSuiteProfiles(), fileExists)
}

func buildSuiteInstallations(products []platform.MSIProduct, profiles []SuiteProfile, fileExists func(string) bool) []SuiteInstallation {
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
	var suites []SuiteInstallation
	for _, profile := range profiles {
		suite := SuiteInstallation{ID: profile.ID, Name: profile.Name, Publisher: profile.Publisher, State: SuiteRecoveryUnsupported}
		for _, product := range products {
			role := SuiteProductShared
			order := suiteOrder(product)
			switch {
			case suiteProfileMatches(profile, product):
				role = SuiteProductCore
			case suiteSatelliteMatches(profile, product):
				role = SuiteProductSatellite
				// Satellites are independent normal products: their internal
				// order is irrelevant as long as every one of them leaves
				// before the host core starts uninstalling.
				order = 0
			default:
				continue
			}
			suite.Products = append(suite.Products, SuiteProduct{Product: product, Role: role, Order: order})
		}
		if len(suite.Products) == 0 {
			// Products uninstalled already does not mean the suite is gone: the
			// install tree and other evidence can still be on disk. Keeping the
			// row listed in the uninstalled state is the only way back to
			// residual scanning after the user dismisses the review panel.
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
		slices.SortFunc(suite.Products, func(a, b SuiteProduct) int {
			if a.Order != b.Order {
				return a.Order - b.Order
			}
			return strings.Compare(asciiLower(a.Product.ProductName), asciiLower(b.Product.ProductName))
		})
		for _, product := range suite.Products {
			// Satellite versions belong to their own lineage (SQL Compact
			// tools 4.x, NuGet 2.x); only the core speaks for the suite.
			if product.Role != SuiteProductCore {
				continue
			}
			if suite.Version == "" || product.Product.Version > suite.Version {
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
		suites = append(suites, suite)
	}
	return suites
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

func SuiteApps(products []platform.MSIProduct) []InstalledApp {
	for i, product := range products {
		if slices.ContainsFunc(builtInSuiteProfiles(), func(profile SuiteProfile) bool { return suiteProfileClaims(profile, product) }) {
			products[i] = platform.ValidateMSIProduct(product)
		}
	}
	suites := BuildSuiteInstallations(products, nil)
	apps := make([]InstalledApp, 0, len(suites))
	for _, suite := range suites {
		apps = append(apps, appFromSuite(suite))
	}
	return apps
}

// suiteFamilyProductsRegistered reports whether any product the suite profile
// claims — core or satellite — is still registered with Windows Installer.
// Residual scanning uses it as the ownership gate for the install tree.
func suiteFamilyProductsRegistered(ctx context.Context, suiteID string) bool {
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
