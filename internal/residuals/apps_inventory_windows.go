package residuals

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func ListInstalledApps(ctx context.Context) ([]InstalledApp, error) {
	return ListInstalledAppsProgress(ctx, nil)
}

// ListInstalledAppsProgress reports the registry list before shortcut discovery
// and again before directory measurement. Measurement walks every install tree,
// so waiting for it leaves the apps page empty.
func ListInstalledAppsProgress(ctx context.Context, onList func([]InstalledApp)) ([]InstalledApp, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	records := platform.ReadWindowsAppRegistrations(ctx)
	apps := make([]InstalledApp, 0, len(records))
	for _, record := range records {
		app := appFromRecord(record)
		app.InstallDate, app.InstallDateRaw = ParseInstallDate(record.InstallDate)
		apps = append(apps, app)
	}
	report := func() {
		if onList != nil && ctx.Err() == nil && len(apps) > 0 {
			onList(slices.Clone(apps))
		}
	}
	providers := platform.ReadBurnDependencyProviders(ctx)
	products, complete := platform.ReadMSIProductInventory(ctx)
	var suiteApps []InstalledApp
	covered := map[string]bool{}
	if complete {
		suiteApps = SuiteApps(products, records, providers)
		covered = burnOwnedProductCoverage(records, products, providers)
	}
	coveredBundles := map[string]bool{}
	for _, record := range records {
		if burnBundleCoveredBySuite(record, suiteApps) {
			coveredBundles[record.RegistryRoot+"\x00"+record.RegistrySubpath] = true
		}
	}
	for _, suiteApp := range suiteApps {
		if suiteApp.Suite == nil {
			continue
		}
		for _, product := range suiteApp.Suite.Products {
			covered[strings.ToUpper(product.Product.ProductCode)] = product.Role != SuiteProductShared
		}
	}
	apps = slices.DeleteFunc(apps, func(app InstalledApp) bool {
		return covered[strings.ToUpper(app.ID)] || coveredBundles[app.RegistryRoot.Label()+"\x00"+app.RegistrySubpath]
	})
	apps = append(apps, suiteApps...)
	report()
	for _, record := range platform.ReadWindowsStoreApps(ctx) {
		app := appFromRecord(record)
		app.InstallDate, app.InstallDateRaw = ParseInstallDate(record.InstallDate)
		apps = append(apps, app)
	}
	candidates := platform.ReadWindowsAppShortcuts(ctx)
	snapshot, err := rules.CurrentRules()
	if err != nil {
		return nil, err
	}
	if local, ok := platform.UserCacheDir(); ok {
		for _, definition := range snapshot.Bundle.Rules {
			if definition.App == nil {
				continue
			}
			for _, relative := range definition.App.Targets {
				target := filepath.Join(local, definition.App.DefaultHome, filepath.FromSlash(relative))
				candidates = append(candidates, platform.ShortcutAppEvidence{Target: target})
			}
		}
	}
	apps = append(apps, discoverAppCandidates(ctx, apps, candidates, platform.CanonicalAppPath, func(target string) *InstalledApp { return nativeInspectSourceApp(target, snapshot) })...)
	report()
	activity := platform.ReadWindowsAppActivity(ctx)
	shortcuts := platform.ReadWindowsShortcutActivity(ctx)
	return EnrichWindowsAppInventory(ctx, apps, activity, shortcuts), ctx.Err()
}
