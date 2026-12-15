package residuals

import (
	"context"
	"slices"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

// macInstalledAndDump gathers the installed-bundle inventory and the parsed
// LaunchServices records in one round. The dump costs several seconds; the
// orphan scan and the owner supplement must share it. Every channel fails
// closed: an incomplete inventory must never authorize orphan cleanup.
func macInstalledAndDump(ctx context.Context) (installed map[string]struct{}, records map[string][]string, ok bool) {
	records, ok = platform.MacRegistrationDump(ctx)
	if !ok {
		return nil, nil, false
	}
	installed, ok = platform.MacSpotlightBundleIDs(ctx)
	if !ok {
		return nil, nil, false
	}
	registered, ok := platform.MacRegisteredLiveIDs(ctx, records)
	if !ok {
		return nil, nil, false
	}
	for id := range registered {
		installed[id] = struct{}{}
	}
	installed = lowerBundleIDs(installed)
	for id := range platform.MacRuntimeBundleIDs(ctx) {
		installed[id] = struct{}{}
	}
	return installed, records, ctx.Err() == nil
}

func ScanOrphanResiduals(ctx context.Context) (*ResidualScanResult, bool) {
	home, ok := platform.UserHome()
	if !ok {
		return nil, false
	}
	installed, records, ok := macInstalledAndDump(ctx)
	if !ok {
		return nil, false
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		return nil, false
	}
	result, err := scanOrphanResidualsWith(ctx, home, installed, snapshot, core.ReadPlistJSON)
	if err != nil {
		return nil, false
	}
	services, err := scanMacLaunchServicesIn(ctx, macLaunchServiceRoots{
		daemons: "/Library/LaunchDaemons", helpers: "/Library/PrivilegedHelperTools",
	}, installed, snapshot, core.ReadPlistJSON)
	if err != nil {
		return nil, false
	}
	if len(services) > 0 {
		result.Items = append(result.Items, services...)
		slices.SortStableFunc(result.Items, func(a, b ResidualItem) int {
			if a.Size() > b.Size() {
				return -1
			}
			if a.Size() < b.Size() {
				return 1
			}
			return 0
		})
		result.TotalFileSize = 0
		for _, item := range result.Items {
			result.TotalFileSize += item.Size()
		}
	}
	removed, known := platform.SupplementBundleOwners(ctx, records, residualOwners(result.Items), installed)
	if !known {
		return nil, false
	}
	platform.SupplementEmbeddedBundleOwners(ctx, records, residualOwners(result.Items), installed)
	for id := range platform.TrashedBundleIDs(ctx, home) {
		removed[id] = struct{}{}
	}
	if ctx.Err() != nil {
		return nil, false
	}
	classifyOrphanEvidence(&result, installed, removed)
	return &result, true
}

func residualOwners(items []ResidualItem) []string {
	var owners []string
	for _, item := range items {
		if id, ok := item.Owner(); ok {
			owners = append(owners, id)
		}
	}
	return owners
}

func OrphanOwnersAllGone(ctx context.Context, items []ResidualItem) bool {
	if len(items) == 0 {
		return false
	}
	home, ok := platform.UserHome()
	if !ok {
		return false
	}
	installed, records, ok := macInstalledAndDump(ctx)
	if !ok {
		return false
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		return false
	}
	if _, known := platform.SupplementBundleOwners(ctx, records, residualOwners(items), installed); !known {
		return false
	}
	platform.SupplementEmbeddedBundleOwners(ctx, records, residualOwners(items), installed)
	return ctx.Err() == nil && orphanOwnersGoneWith(items, home, installed, snapshot.Definition("residual-macos"), core.ReadPlistJSON)
}
