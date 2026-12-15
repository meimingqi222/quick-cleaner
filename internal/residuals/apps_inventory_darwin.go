package residuals

import (
	"context"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func ListInstalledApps(ctx context.Context) ([]InstalledApp, error) {
	if _, err := rules.CurrentRules(); err != nil {
		return nil, err
	}
	records := platform.ReadMacAppRecordsSized(ctx, core.IndexedDirectorySize)
	apps := make([]InstalledApp, 0, len(records))
	for _, record := range records {
		if ctx.Err() != nil {
			break
		}
		app := appFromRecord(record)
		if app.InstallLocation != nil {
			app.UninstallString = MacAppUninstaller(*app.InstallLocation, app.RegistrySubpath)
			app.UninstallerMissing = app.UninstallString == nil
		}
		apps = append(apps, app)
	}
	return apps, ctx.Err()
}
