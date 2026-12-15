package app

import (
	"context"
	"fmt"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func uninstallApp(a residuals.InstalledApp) error { return residuals.RunMacAppUninstaller(a) }
func scanAppResiduals(ctx context.Context, a residuals.InstalledApp) (residuals.ResidualScanResult, error) {
	return residuals.ScanAppResiduals(ctx, a)
}
func appResidualsAllowed(ctx context.Context, a residuals.InstalledApp, _ []residuals.ResidualItem) bool {
	present, known := platform.BundleIsStillInstalled(ctx, a.RegistrySubpath)
	return known && !present && ctx.Err() == nil
}
func verifyResiduals(ctx context.Context, items []residuals.ResidualItem) ([]residuals.ResidualItem, error) {
	return residuals.VerifyAppResiduals(ctx, items)
}
func cleanResiduals(ctx context.Context, items []residuals.ResidualItem, p *core.CleanProgress, owners ...string) core.CleanReport {
	return residuals.CleanAppResiduals(ctx, items, p, owners...)
}
func scanOrphans(ctx context.Context) (*residuals.ResidualScanResult, error) {
	result, known := residuals.ScanOrphanResiduals(ctx)
	if !known {
		return nil, fmt.Errorf("orphan owner evidence unavailable; no cleanup authorized")
	}
	return result, nil
}
func orphanAbsent(ctx context.Context, items []residuals.ResidualItem) bool {
	return residuals.OrphanOwnersAllGone(ctx, items)
}
func newDiskOwner(ctx context.Context) (diskOwner, error) { return core.NewMacDiskIndex(ctx) }
func scanNativeVolume(ctx context.Context, v core.VolumeID) (*core.ScanResult, error) {
	s, err := core.ScanVolume(ctx, v, 0)
	return &s, err
}
