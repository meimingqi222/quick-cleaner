package core

import (
	"context"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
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
	return lowerBundleIDs(installed), records, ctx.Err() == nil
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
	snapshot, err := CurrentRules()
	if err != nil {
		return nil, false
	}
	result, err := scanOrphanResidualsIn(ctx, home, installed, snapshot)
	if err != nil {
		return nil, false
	}
	removed, known := platform.SupplementBundleOwners(ctx, records, residualOwners(result.Items), installed)
	if !known {
		return nil, false
	}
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
	installed, records, ok := macInstalledAndDump(ctx)
	if !ok {
		return false
	}
	if _, known := platform.SupplementBundleOwners(ctx, records, residualOwners(items), installed); !known {
		return false
	}
	return ctx.Err() == nil && orphanOwnersGone(items, installed)
}
