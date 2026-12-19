package cli

import (
	"context"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
)

// Seams so tests never list or quit the user's real applications.
var (
	findRunningApps  = core.FindRunningApps
	closeRunningApps = func(apps []core.RunningApp, cancelled func() bool) []core.Text {
		return core.CloseRunningApps(apps, 8*time.Second, cancelled)
	}
)

func executeJunk(ctx context.Context, items []core.ScanItem, selected []bool, bytes uint64, closeApps bool) *cleanupReport {
	var chosen []core.ScanItem
	for i, item := range items {
		if selected[i] {
			chosen = append(chosen, item)
		}
	}
	// Headless runs cannot ask: without --close-apps a running owner app's
	// caches are left out; with it, the app is asked to quit normally first.
	apps := findRunningApps(chosen)
	leftOut := map[string]bool{}
	var running []runningAppReport
	if !closeApps {
		for _, app := range apps {
			for _, path := range app.Paths {
				leftOut[path] = true
			}
		}
	}
	var targets []core.CleanTarget
	var files uint64
	for _, item := range chosen {
		if leftOut[item.Path] {
			bytes -= min(bytes, item.Size)
			continue
		}
		targets = append(targets, item.CleanTarget())
		files += item.FileCount
	}
	p := cleaner.NewCleanProgress(files, bytes)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			p.RequestCancel()
		case <-done:
		}
	}()
	if ctx.Err() != nil {
		p.RequestCancel()
	}
	var still []core.Text
	if closeApps && len(apps) > 0 {
		still = closeRunningApps(apps, p.Cancelled)
	}
	// Owner gate: targets of apps that did not quit stay out, exactly like
	// the !closeApps left-out above. CleanTargets' per-leaf execution relies
	// on this gate instead of a whole-tree occupancy probe.
	if len(still) > 0 {
		stillNames := make(map[string]bool, len(still))
		for _, s := range still {
			stillNames[s.Get(core.English)] = true
		}
		for _, app := range apps {
			if stillNames[app.Name.Get(core.English)] {
				for _, path := range app.Paths {
					leftOut[path] = true
				}
			}
		}
		kept := targets[:0]
		for _, target := range targets {
			if !leftOut[target.Path] {
				kept = append(kept, target)
			}
		}
		targets = kept
	}
	for _, app := range apps {
		name := app.Name.Get(core.English)
		stays := false
		for _, s := range still {
			stays = stays || s.Get(core.English) == name
		}
		running = append(running, runningAppReport{Name: name, Paths: app.Paths, Closed: closeApps, StillRunning: stays})
	}
	report := core.CleanTargets(targets, p)
	result := cleanupOutcome(report, p)
	result.RunningApps = running
	result.Skipped += uint(len(leftOut))
	// A run where every target was skipped as in use changed nothing; it is
	// reported but not recorded as a cleanup.
	if len(targets) > 0 && (result.OK > 0 || result.DeletedFiles > 0 || len(result.Failed)+len(result.Manual) > 0) {
		paths := make([]string, len(targets))
		for i, t := range targets {
			paths[i] = t.Path
		}
		core.RecordHistory("cli_clean", paths, result.OK, result.Skipped, uint(len(result.Failed)+len(result.Manual)), result.FreedBytes)
	}
	return result
}

func cleanupOutcome(report core.CleanReport, p *cleaner.CleanProgress) *cleanupReport {
	snap := p.Snapshot()
	failed, skipped := p.SplitFailures(report.Failed)
	result := &cleanupReport{
		OK: report.OK, Skipped: report.Skipped,
		Failed: failed, Manual: report.Manual, SkippedItems: append(append([]cleaner.CleanFailure{}, report.SkippedItems...), skipped...),
		Remaining: report.RemainingLive, Executions: report.PlanExecutions,
		DeletedFiles: snap.Files, FreedBytes: snap.Bytes,
	}
	result.Skipped += uint(len(skipped))
	for _, info := range report.FailInfo {
		if info.FailedLeaves > 0 && info.FailedLeaves == info.SkippedLeaves {
			result.SkippedTargets = append(result.SkippedTargets, info)
		} else {
			result.Failures = append(result.Failures, info)
		}
	}
	return result
}
