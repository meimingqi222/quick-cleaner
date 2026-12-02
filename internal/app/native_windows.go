package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func uninstallApp(a core.InstalledApp) error {
	if a.Suite != nil {
		return core.RunSuiteRecoveryUninstaller(a)
	}
	if a.Discovery != nil {
		return core.RunDiscoveredAppUninstallerReported(a).Result
	}
	if a.IsAppxPackage() {
		return core.RunStoreAppUninstallerReported(a).Result
	}
	return core.RunRegisteredAppUninstallerReported(a).Result
}
func scanAppResiduals(ctx context.Context, a core.InstalledApp) (core.ResidualScanResult, error) {
	return core.ScanAppResiduals(ctx, a)
}
func appResidualsAllowed(ctx context.Context, a core.InstalledApp, items []core.ResidualItem) bool {
	if ctx.Err() != nil {
		return false
	}
	if a.Discovery != nil {
		return core.ValidateDiscoveredResidualClean(ctx, a, items) == nil
	}
	if a.Suite != nil {
		return suiteResidualCleanupAllowed(a.Suite, core.SuiteOrphanedSatelliteRegistered(ctx, a.Suite), platform.MSIProductInstalled)
	}
	if a.IsAppxPackage() {
		return storeResidualsAllowed(a, platform.WindowsStoreFamilyPresent)
	}
	if a.RegistrySubpath == "" {
		return false
	}
	if a.RegistryRoot != core.AppHKLM && a.RegistryRoot != core.AppHKLM32 && a.RegistryRoot != core.AppHKCU {
		return false
	}
	return !platform.AppRegistrationPresent(a.RegistryRoot.Label(), a.RegistrySubpath)
}
func storeResidualsAllowed(a core.InstalledApp, present func(string) bool) bool {
	parts := strings.Split(a.RegistrySubpath, "_")
	if !platform.ValidAppxPackageFullName(a.RegistrySubpath) || len(parts) != 5 || parts[0] == "" || parts[4] == "" {
		return false
	}
	family := parts[0] + "_" + parts[4]
	return strings.EqualFold(a.PackageFamilyName, family) && !present(family)
}

func suiteResidualCleanupAllowed(suite *core.SuiteInstallation, familyRegistered bool, installed func(string) bool) bool {
	if familyRegistered {
		return false
	}
	return !core.SuiteResidualCleanupBlocked(suite, installed)
}

func verifyResiduals(ctx context.Context, items []core.ResidualItem) ([]core.ResidualItem, error) {
	return core.VerifyAppResiduals(ctx, items)
}
func cleanResiduals(ctx context.Context, items []core.ResidualItem, p *core.CleanProgress, _ ...string) core.CleanReport {
	return core.CleanAppResiduals(ctx, items, p)
}
func scanOrphans(context.Context) (*core.ResidualScanResult, error) {
	return nil, fmt.Errorf("orphan residual inventory is implemented for macOS only")
}
func orphanAbsent(context.Context, []core.ResidualItem) bool { return false }
func newDiskOwner(ctx context.Context) (diskOwner, error)    { return core.NewWindowsDiskIndex(ctx) }
func scanNativeVolume(ctx context.Context, v core.VolumeID) (*core.ScanResult, error) {
	// The directory ranking is only the CLI top-N list. Junk, disk and search
	// do not read it, matching the Rust GUI scans that pass top_n 0.
	s, err := core.ScanVolume(ctx, v, 0)
	return &s, err
}
