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

func uninstallApp(a residuals.InstalledApp) error { return residuals.RunMacAppUninstaller(a) }
func scanAppResiduals(ctx context.Context, a residuals.InstalledApp) (residuals.ResidualScanResult, error) {
	return residuals.ScanAppResiduals(ctx, a)
}
func appResidualsAllowed(ctx context.Context, a residuals.InstalledApp, items []residuals.ResidualItem) bool {
	// The app absence probe says nothing about an embedded helper that
	// another app can still use. Refuse stale cross-owner selections too.
	for _, item := range items {
		if owner, ok := item.Owner(); ok && !strings.EqualFold(owner, a.RegistrySubpath) {
			return false
		}
	}
	present, known := platform.BundleIsStillInstalled(ctx, a.RegistrySubpath)
	return known && !present && ctx.Err() == nil
}
func verifyResiduals(ctx context.Context, items []residuals.ResidualItem) ([]residuals.ResidualItem, error) {
	return residuals.VerifyAppResiduals(ctx, items)
}
func cleanResiduals(ctx context.Context, items []residuals.ResidualItem, p *cleaner.CleanProgress, owners ...string) core.CleanReport {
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
func newDiskOwner(ctx context.Context) (diskOwner, error) { return diskindex.NewMacDiskIndex(ctx) }
func scanNativeVolume(ctx context.Context, v diskindex.VolumeID) (*diskindex.ScanResult, error) {
	s, err := diskindex.ScanVolume(ctx, v, 0)
	return &s, err
}
