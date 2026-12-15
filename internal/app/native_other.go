//go:build !windows && !darwin

package app

import (
	"context"
	"errors"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func uninstallApp(residuals.InstalledApp) error {
	return errors.New("application removal is supported on Windows and macOS only")
}
func scanAppResiduals(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
	return residuals.ResidualScanResult{}, errors.New("application residual inventory is supported on Windows and macOS only")
}
func appResidualsAllowed(context.Context, residuals.InstalledApp, []residuals.ResidualItem) bool {
	return false
}
func verifyResiduals(context.Context, []residuals.ResidualItem) ([]residuals.ResidualItem, error) {
	return nil, errors.New("native residual verification unavailable")
}
func cleanResiduals(_ context.Context, items []residuals.ResidualItem, _ *cleaner.CleanProgress, _ ...string) core.CleanReport {
	var report core.CleanReport
	for _, item := range items {
		report.Record(item.Kind.DisplayLabel(), cleaner.CleanFailed)
	}
	return report
}
func scanOrphans(context.Context) (*residuals.ResidualScanResult, error) {
	return nil, errors.New("orphan residual inventory is implemented for macOS only")
}
func orphanAbsent(context.Context, []residuals.ResidualItem) bool { return false }
func newDiskOwner(context.Context) (diskOwner, error)             { return nil, nil }
func scanNativeVolume(context.Context, diskindex.VolumeID) (*diskindex.ScanResult, error) {
	return nil, errors.New("native volume indexing is supported on Windows and macOS only")
}
