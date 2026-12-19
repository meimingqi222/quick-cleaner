package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func uninstallApp(a residuals.InstalledApp) error {
	if a.Suite != nil {
		return residuals.RunSuiteRecoveryUninstaller(a)
	}
	if a.Discovery != nil {
		return residuals.RunDiscoveredAppUninstallerReported(a).Result
	}
	if a.IsAppxPackage() {
		return residuals.RunStoreAppUninstallerReported(a).Result
	}
	return residuals.RunRegisteredAppUninstallerReported(a).Result
}
func scanAppResiduals(ctx context.Context, a residuals.InstalledApp) (residuals.ResidualScanResult, error) {
	return residuals.ScanAppResiduals(ctx, a)
}
func appResidualsAllowed(ctx context.Context, a residuals.InstalledApp, items []residuals.ResidualItem) bool {
	if ctx.Err() != nil {
		return false
	}
	if a.Discovery != nil {
		return residuals.ValidateDiscoveredResidualClean(ctx, a, items) == nil
	}
	if a.Suite != nil {
		return suiteResidualCleanupAllowed(a.Suite, residuals.SuiteOrphanedSatelliteRegistered(ctx, a.Suite), platform.MSIProductInstalled)
	}
	if a.IsAppxPackage() {
		return storeResidualsAllowed(a, platform.WindowsStoreFamilyPresent)
	}
	if a.RegistrySubpath == "" {
		return false
	}
	if a.RegistryRoot != residuals.AppHKLM && a.RegistryRoot != residuals.AppHKLM32 && a.RegistryRoot != residuals.AppHKCU {
		return false
	}
	if len(items) > 0 && items[0].IsRegisteredRemnant() {
		return residuals.RegisteredRemnantsAllowed(ctx, a, items)
	}
	return !platform.AppRegistrationPresent(a.RegistryRoot.Label(), a.RegistrySubpath)
}
func storeResidualsAllowed(a residuals.InstalledApp, present func(string) bool) bool {
	parts := strings.Split(a.RegistrySubpath, "_")
	if !platform.ValidAppxPackageFullName(a.RegistrySubpath) || len(parts) != 5 || parts[0] == "" || parts[4] == "" {
		return false
	}
	family := parts[0] + "_" + parts[4]
	return strings.EqualFold(a.PackageFamilyName, family) && !present(family)
}

func suiteResidualCleanupAllowed(suite *residuals.SuiteInstallation, familyRegistered bool, installed func(string) bool) bool {
	if familyRegistered {
		return false
	}
	return !residuals.SuiteResidualCleanupBlocked(suite, installed)
}

func verifyResiduals(ctx context.Context, items []residuals.ResidualItem) ([]residuals.ResidualItem, error) {
	return residuals.VerifyAppResiduals(ctx, items)
}
func cleanResiduals(ctx context.Context, items []residuals.ResidualItem, p *cleaner.CleanProgress, _ ...string) core.CleanReport {
	return residuals.CleanAppResiduals(ctx, items, p)
}
func scanOrphans(context.Context) (*residuals.ResidualScanResult, error) {
	return nil, fmt.Errorf("orphan residual inventory is implemented for macOS only")
}
func orphanAbsent(context.Context, []residuals.ResidualItem) bool { return false }
func newDiskOwner(ctx context.Context) (diskOwner, error)         { return diskindex.NewWindowsDiskIndex(ctx) }
func scanNativeVolume(ctx context.Context, v diskindex.VolumeID) (*diskindex.ScanResult, error) {
	// The directory ranking is only the CLI top-N list. Junk, disk and search
	// do not read it, matching the Rust GUI scans that pass top_n 0.
	s, err := diskindex.ScanVolume(ctx, v, 0)
	return &s, err
}
