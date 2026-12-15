package core

import (
	"context"
	"strings"
)

type macResidualCleaner struct {
	needsPrivilege func(string) bool
	elevated       func(context.Context, []string, func(string) bool) map[string]bool
	bootout        func(context.Context, string)
	removeService  func(context.Context, ResidualItem) CleanResult
	deactivate     func(context.Context, ResidualKind) CleanResult
	dispose        func(string, Disposal, *CleanProgress) CleanResult
	disposeRelaxed func(string, Disposal, *CleanProgress) CleanResult
}

func cleanMacResidualsWith(ctx context.Context, items []ResidualItem, progress *CleanProgress, spot map[string]SpotCheck, native macResidualCleaner, booted ...map[string]bool) CleanReport {
	var bootedJobs map[string]bool
	if len(booted) > 0 {
		bootedJobs = booted[0]
	}
	var report CleanReport
	var origin *RuleSnapshot
	for _, item := range items {
		if item.Rule == nil {
			continue
		}
		if origin == nil {
			origin = item.Rule.origin
		}
		if item.Rule.origin != origin || item.Rule.Revalidate() != nil {
			for _, rejected := range items {
				report.RecordTarget(CleanFailure{ID: rejected.Kind.DisplayLabel()}, CleanFailed)
			}
			return report
		}
	}
	var elevated []string
	identities := map[string]*TargetIdentity{}
	for _, item := range items {
		if ctx.Err() != nil || progress.Cancelled() {
			break
		}
		switch item.Kind.Type {
		case ResidualFile, ResidualDirectory:
			path := item.Kind.Path
			progress.Note(path)
			state, known := spot[path]
			if !known || state != SpotClear {
				reason := FailUnverified
				if state == SpotBusy && known {
					reason = FailInUse
				}
				report.Record(path, progress.fail(path, reason))
				continue
			}
			if item.Identity == nil || !item.Identity.Recheck(path) {
				report.Record(path, progress.fail(path, FailChanged))
				continue
			}
			if residualNeedsElevation(path, native.needsPrivilege) {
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
				report.Record(path, progress.fail(path, FailChanged))
				continue
			}
			dispose := native.dispose
			if residualRelaxDatabaseGuard(item, bootedJobs) {
				if native.disposeRelaxed != nil {
					dispose = native.disposeRelaxed
				} else {
					dispose = residualDisposeRelaxed
				}
			}
			report.Record(path, dispose(path, residualDisposal(item), progress))
		case ResidualSystemExtension:
			report.RecordTarget(CleanFailure{ID: item.Kind.BundleID}, native.deactivate(ctx, item.Kind))
		case ResidualLaunchService:
			progress.Note(item.Kind.ServiceLabel)
			if native.removeService == nil {
				report.RecordTarget(CleanFailure{ID: item.Kind.ServiceLabel}, CleanManualAction)
				continue
			}
			report.RecordTarget(CleanFailure{ID: item.Kind.ServiceLabel}, native.removeService(ctx, item))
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
			return IsElevatedResidualTarget(path) || !IsLiveDatabase(path)
		})
		for _, path := range elevated {
			if removed[path] {
				report.Record(path, CleanOK)
			} else {
				report.Record(path, progress.fail(path, FailUnverified))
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
func residualDisposal(item ResidualItem) Disposal {
	if item.Confidence != Certain || item.Evidence != EvidenceExactBundleID {
		return RecycleBin
	}
	if _, exact := item.Owner(); !exact {
		return RecycleBin
	}
	switch item.Source {
	case ResidualCacheDir, ResidualLogDir, ResidualRecentDocumentList:
		return Permanent
	default:
		return RecycleBin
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
