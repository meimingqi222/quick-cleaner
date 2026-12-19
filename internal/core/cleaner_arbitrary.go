package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"log"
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
// the root's absence afterwards). Other platforms retain the whole-target probe.
func CleanArbitraryItemsLeafGated(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress) CleanReport {
	if runtime.GOOS != "windows" {
		return CleanArbitraryItems(items, disposal, p)
	}
	return cleanArbitraryItems(items, disposal, p, nil, true)
}

// CleanArbitraryItemsWithSpot disposes arbitrary captured targets using caller-supplied occupancy results.
func CleanArbitraryItemsWithSpot(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck) CleanReport {
	return cleanArbitraryItems(items, disposal, p, spot, false)
}

func cleanArbitraryItems(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck, explicitWindows bool) CleanReport {
	var report CleanReport
	for _, t := range items {
		if p.Cancelled() {
			break
		}
		path := t.Path
		p.Note(path)
		state, present := spot[path]
		if explicitWindows {
			present = true
			if disposal == cleaner.Permanent {
				state = cleaner.SpotClear
			} else {
				state = treeOccupancy(path, false, p)
				if state == cleaner.SpotBudgetExceeded && t.Operation.Kind == OpTree {
					state = cleaner.SpotClear
				}
			}
		}
		switch {
		case present && state == cleaner.SpotBusy:
			report.Record(path, p.Fail(path, cleaner.FailInUse))
			continue
		case !present || state != cleaner.SpotClear:
			report.Record(path, p.Fail(path, cleaner.FailUnverified))
			continue
		}
		if cleaner.IsProtected(path) {
			report.Record(path, p.ProtectedSkip())
			continue
		}
		if md, err := os.Lstat(path); err == nil && md.IsDir() != (t.Operation.Kind == OpTree) {
			report.Record(path, p.Fail(path, cleaner.FailChanged))
			continue
		}
		if t.Identity == nil || !t.Identity.Recheck(path) {
			report.Record(path, p.Fail(path, cleaner.FailChanged))
			continue
		}
		report.Record(path, cleaner.Dispose(path, disposal, p))
	}
	log.Printf("[删除] 跳过和探测统计 %s", p.ReasonSummary())
	return report
}
