package residuals

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// CleanAppResiduals accepts explicitly selected, post-uninstall candidates. The
// caller must confirm application absence (or OrphanOwnersAllGone for orphans).
// owners carries the owning bundle identities — for app scans the app's bundle
// IDs, for orphan leftovers each item's Owner — so registered launchd jobs that
// keep a daemon writing to the candidates can be booted out first. Without a
// plist on disk (SMAppService/BTM registrations), the job is invisible to the
// file scan yet keeps the database guards permanently refusing.
func CleanAppResiduals(ctx context.Context, items []ResidualItem, progress *cleaner.CleanProgress, owners ...string) core.CleanReport {
	var paths []string
	for _, item := range items {
		if item.Kind.Type == ResidualFile || item.Kind.Type == ResidualDirectory {
			paths = append(paths, item.Kind.Path)
		}
	}
	booted := residualLaunchdBootouts(ctx, items, owners)
	return cleanMacResidualsWith(ctx, items, progress, cleaner.SpotCheckInUse(paths), macResidualCleaner{
		needsPrivilege: platform.NeedsResidualElevation,
		elevated:       platform.RemovePrivilegedResiduals,
		bootout: func(ctx context.Context, path string) {
			platform.RunCommandTreeContext(ctx, exec.Command("/bin/launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), path), 3*time.Second)
		},
		removeService: func(ctx context.Context, item ResidualItem) cleaner.CleanResult {
			if !launchServiceCurrent(item, "/Library/PrivilegedHelperTools", core.ReadPlistJSON) {
				return cleaner.CleanFailed
			}
			if !platform.RemovePrivilegedLaunchService(ctx, item.Kind.ServiceLabel, item.Kind.BundleID, item.Kind.Path, item.Kind.ServiceHelper) {
				return cleaner.CleanFailed
			}
			return cleaner.CleanOK
		},
		deactivate: deactivateMacSystemExtension,
		dispose:    cleaner.Dispose,
	}, booted)
}

// residualLaunchdBootouts unloads user launchd jobs owned by the uninstalled
// app (or by orphan owners) — LoginItems/SMAppService registrations have no
// plist residual to delete, and their KeepAlive daemons keep sqlite WALs open
// and fresh, which both occupancy probes and the live-database guard refuse.
// Returned labels are exactly those bootout unregistered.
func residualLaunchdBootouts(ctx context.Context, items []ResidualItem, owners []string) map[string]bool {
	needles := append([]string(nil), owners...)
	for _, item := range items {
		if owner, ok := item.Owner(); ok && item.Confidence == Certain {
			needles = append(needles, owner)
		}
	}
	if len(needles) == 0 {
		return nil
	}
	run, ok := platform.RunCommandTreeContext(ctx, exec.Command("/bin/launchctl", "print", fmt.Sprintf("gui/%d", os.Getuid())), 3*time.Second)
	if !ok || !run.OK {
		return nil
	}
	all := parseLaunchdServices(string(run.Stdout))
	booted := map[string]bool{}
	for _, needle := range needles {
		needle = asciiLower(strings.TrimSpace(needle))
		if needle == "" {
			continue
		}
		for _, label := range all {
			// A namespace prefix is not authority to stop an unselected
			// helper. Typed services have their own explicit removal path.
			if booted[label] || !strings.EqualFold(label, needle) {
				continue
			}
			domain := fmt.Sprintf("gui/%d", os.Getuid())
			if out, ok := platform.RunCommandTreeContext(ctx, exec.Command("/bin/launchctl", "bootout", domain+"/"+label), 10*time.Second); !ok || !out.OK {
				// The job may live in a parent domain registration only; a
				// failed bootout simply leaves the conservative guards armed.
				continue
			}
			booted[label] = true
		}
	}
	return booted
}

func deactivateMacSystemExtension(ctx context.Context, extension ResidualKind) cleaner.CleanResult {
	run, ok := platform.RunCommandTreeContext(ctx, exec.Command("/usr/bin/csrutil", "status"), 3*time.Second)
	if !ok || strings.Contains(string(run.Stdout), "enabled") {
		return cleaner.CleanManualAction
	}
	platform.RunCommandTreeContext(ctx, exec.Command("/usr/bin/systemextensionsctl", "uninstall", extension.TeamID, extension.BundleID), 30*time.Second)
	listed, known := listMacSystemExtensions(ctx)
	if !known || slices.ContainsFunc(listed, func(active ResidualKind) bool { return asciiLower(active.BundleID) == asciiLower(extension.BundleID) }) {
		return cleaner.CleanFailed
	}
	return cleaner.CleanOK
}
