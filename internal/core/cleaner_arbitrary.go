package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"os"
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

// CleanArbitraryItemsWithSpot disposes arbitrary captured targets using caller-supplied occupancy results.
func CleanArbitraryItemsWithSpot(items []ArbitraryTarget, disposal cleaner.Disposal, p *cleaner.CleanProgress, spot map[string]cleaner.SpotCheck) CleanReport {
	var report CleanReport
	for _, t := range items {
		if p.Cancelled() {
			break
		}
		path := t.Path
		p.Note(path)
		state, known := spot[path]
		if !known || state != cleaner.SpotClear {
			reason := cleaner.FailUnverified
			if known && state == cleaner.SpotBusy {
				reason = cleaner.FailInUse
			}
			report.Record(path, p.Fail(path, reason))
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
