package residuals

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"strings"
)

type macResidualCleaner struct {
	needsPrivilege func(string) bool
	elevated       func(context.Context, []string, func(string) bool) map[string]bool
	bootout        func(context.Context, string)
	removeService  func(context.Context, ResidualItem) cleaner.CleanResult
	deactivate     func(context.Context, ResidualKind) cleaner.CleanResult
	dispose        func(string, cleaner.Disposal, *cleaner.CleanProgress) cleaner.CleanResult
	disposeRelaxed func(string, cleaner.Disposal, *cleaner.CleanProgress) cleaner.CleanResult
}

func cleanMacResidualsWith(ctx context.Context, items []ResidualItem, progress *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck, native macResidualCleaner, booted ...map[string]bool) core.CleanReport {
	var bootedJobs map[string]bool
	if len(booted) > 0 {
		bootedJobs = booted[0]
	}
	var report core.CleanReport
	var origin *rules.RuleSnapshot
	for _, item := range items {
		if item.Rule == nil {
			continue
		}
		if origin == nil {
			origin = item.Rule.Origin()
		}
		if item.Rule.Origin() != origin || item.Rule.Revalidate() != nil {
			for _, rejected := range items {
				report.RecordTarget(cleaner.CleanFailure{ID: rejected.Kind.DisplayLabel()}, cleaner.CleanFailed)
			}
			return report
		}
	}
	var elevated []string
	identities := map[string]*cleaner.TargetIdentity{}
	for _, item := range items {
		if ctx.Err() != nil || progress.Cancelled() {
			break
		}
		switch item.Kind.Type {
		case ResidualFile, ResidualDirectory:
			path := item.Kind.Path
			progress.Note(path)
			state, known := spot[path]
			if !known || state != cleaner.SpotClear {
				reason := cleaner.FailUnverified
				if state == cleaner.SpotBusy && known {
					reason = cleaner.FailInUse
				}
				report.Record(path, progress.Fail(path, reason))
				continue
			}
			if item.Identity == nil || !item.Identity.Recheck(path) {
				report.Record(path, progress.Fail(path, cleaner.FailChanged))
				continue
			}
			if residualUsesPrivilegedRemoval(item, native.needsPrivilege) {
				elevated = append(elevated, path)
				identities[path] = item.Identity
				continue
			}
			if item.Source == ResidualLaunchAgent {
				native.bootout(ctx, path)
			}
			// Bootout can execute a job's shutdown handler. Revalidate again rather
			// than granting that handler authority to replace the selected target.
			if ctx.Err() != nil || progress.Cancelled() {
				break
			}
			if !item.Identity.Recheck(path) {
				report.Record(path, progress.Fail(path, cleaner.FailChanged))
				continue
			}
			dispose := native.dispose
			if residualRelaxDatabaseGuard(item, bootedJobs) {
				if native.disposeRelaxed != nil {
					dispose = native.disposeRelaxed
				} else {
					dispose = cleaner.ResidualDisposeRelaxed
				}
			}
			report.Record(path, dispose(path, residualDisposal(item), progress))
		case ResidualSystemExtension:
			report.RecordTarget(cleaner.CleanFailure{ID: item.Kind.BundleID}, native.deactivate(ctx, item.Kind))
		case ResidualLaunchService:
			progress.Note(item.Kind.ServiceLabel)
			if native.removeService == nil {
				report.RecordTarget(cleaner.CleanFailure{ID: item.Kind.ServiceLabel}, cleaner.CleanManualAction)
				continue
			}
			report.RecordTarget(cleaner.CleanFailure{ID: item.Kind.ServiceLabel}, native.removeService(ctx, item))
		}
	}
	if len(elevated) > 0 && ctx.Err() == nil && !progress.Cancelled() {
		removed := native.elevated(ctx, elevated, func(path string) bool {
			identity := identities[path]
			if ctx.Err() != nil || progress.Cancelled() || identity == nil || !identity.Recheck(path) || !residualNeedsElevation(path, native.needsPrivilege) {
				return false
			}
			// Permission-only targets still need the ordinary database protection;
			// elevation must not bypass the gate normally enforced by Dispose.
			return cleaner.IsElevatedResidualTarget(path) || !cleaner.IsLiveDatabase(path)
		})
		for _, path := range elevated {
			if removed[path] {
				report.Record(path, cleaner.CleanOK)
			} else {
				report.Record(path, progress.Fail(path, cleaner.FailUnverified))
			}
		}
	}
	return report
}

// residualDisposal deletes proven exact-owner ephemeral caches, logs, and MRU
// lists permanently so uninstall cleanup frees space immediately instead of
// flooding Trash. Display-name/slug matches, CrashReporter name-prefix files,
// app data, containers, preferences, launch agents, and all Possible candidates
// lack an independently verified bundle-ID owner and stay recoverable in
// RecycleBin.
func residualDisposal(item ResidualItem) cleaner.Disposal {
	if item.Confidence != Certain || item.Evidence != EvidenceExactBundleID {
		return cleaner.RecycleBin
	}
	if _, exact := item.Owner(); !exact {
		return cleaner.RecycleBin
	}
	switch item.Source {
	case ResidualCacheDir, ResidualLogDir, ResidualRecentDocumentList:
		return cleaner.Permanent
	default:
		return cleaner.RecycleBin
	}
}

// residualLabelOwnedBy matches a launchd label to a bundle identity on a
// component boundary: exact label or a strict sub-label, never a substring —
// com.vendor.app2 must not boot com.vendor.app22's jobs.
func residualLabelOwnedBy(label, id string) bool {
	label, id = asciiLower(label), asciiLower(id)
	return label == id || strings.HasPrefix(label, id+".")
}

// Only a confirmed exact owner whose own job was unloaded can relax freshness.
// A parent app's updater says nothing about another helper or a sibling app.
func residualRelaxDatabaseGuard(item ResidualItem, booted map[string]bool) bool {
	owner, ok := item.Owner()
	if !ok || item.Confidence != Certain || item.Evidence != EvidenceExactBundleID {
		return false
	}
	for label, unloaded := range booted {
		if unloaded && strings.EqualFold(label, owner) {
			return true
		}
	}
	return false
}
