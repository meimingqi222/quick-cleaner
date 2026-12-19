package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"os"
	"runtime"
)

type ArbitraryTarget struct {
	Path      string
	Identity  *cleaner.TargetIdentity
	Operation Operation
}

func CaptureArbitraryTarget(path string) ArbitraryTarget {
	t := ArbitraryTarget{Path: path, Operation: Operation{Kind: OpFile}}
	if id, ok := cleaner.CaptureIdentity(path); ok {
		t.Identity = &id
	}
	if md, err := os.Lstat(path); err == nil && md.IsDir() && !cleaner.IsLink(md) {
		t.Operation.Kind = OpTree
	}
	return t
}

func CleanArbitrary(paths []string, disposal cleaner.Disposal, p *cleaner.CleanProgress) CleanReport {
	items := make([]ArbitraryTarget, len(paths))
	for i, path := range paths {
		items[i] = CaptureArbitraryTarget(path)
	}
	return CleanArbitraryItems(items, disposal, p)
}

func CleanArbitraryItems(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress) CleanReport {
	paths := make([]string, len(items))
	for i, t := range items {
		paths[i] = t.Path
	}
	return CleanArbitraryItemsWithSpot(items, disposal, p, cleaner.SpotCheckInUse(paths))
}

// CleanArbitraryItemsLeafGated disposes arbitrary targets the user explicitly
// selected and confirmed (disk lens, declutter). On Windows permanent disposal
// skips the whole-tree occupancy probe and deletes every leaf through an
// exclusive open, so a locked or unverified leaf stays and is reported instead
// of an over-budget probe permanently refusing a large tree. Recycling stays a
// whole-tree Shell move: a lock the probe actually found still refuses the
// target, but an over-budget "unknown" verdict attempts the move (verified by
// the root's absence afterwards) instead of dead-ending the tree. Junk OpTree
// targets keep their all-or-nothing gate in CleanTargets; other OSes have no
// share modes and keep the whole-target probe.
func CleanArbitraryItemsLeafGated(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress) CleanReport {
	paths := make([]string, len(items))
	for i, t := range items {
		paths[i] = t.Path
	}
	if runtime.GOOS == "windows" {
		if disposal == cleaner.Permanent {
			return cleanArbitraryItems(items, disposal, p, nil, true)
		}
		return cleanArbitraryItems(items, disposal, p, cleaner.SpotCheckInUse(paths), true)
	}
	return CleanArbitraryItemsWithSpot(items, disposal, p, cleaner.SpotCheckInUse(paths))
}

// CleanArbitraryItemsWithSpot disposes arbitrary captured targets using caller-supplied occupancy results.
func CleanArbitraryItemsWithSpot(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck) CleanReport {
	return cleanArbitraryItems(items, disposal, p, spot, false)
}

func cleanArbitraryItems(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck, unknownOK bool) CleanReport {
	var report CleanReport
	for _, t := range items {
		if p.Cancelled() {
			break
		}
		path := t.Path
		p.Note(path)
		state, present := spot[path]
		switch {
		case present && state == cleaner.SpotBusy:
			report.Record(path, p.Fail(path, cleaner.FailInUse))
			continue
		case !unknownOK && (!present || state != cleaner.SpotClear):
			report.Record(path, p.Fail(path, cleaner.FailUnverified))
			continue
		}
		if cleaner.IsProtected(path) {
			report.Record(path, cleaner.CleanSkipped)
			continue
		}
		if md, err := os.Lstat(path); err == nil && md.IsDir() != (t.Operation.Kind == OpTree) {
			report.Record(path, p.Fail(path, cleaner.FailChanged))
			continue
		}
		if t.Identity != nil && !t.Identity.Recheck(path) {
			report.Record(path, p.Fail(path, cleaner.FailChanged))
			continue
		}
		report.Record(path, cleaner.Dispose(path, disposal, p))
	}
	return report
}
