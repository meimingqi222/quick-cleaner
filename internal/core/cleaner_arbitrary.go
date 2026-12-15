package core

import "os"

type ArbitraryTarget struct {
	Path      string
	Identity  *TargetIdentity
	Operation Operation
}

func CaptureArbitraryTarget(path string) ArbitraryTarget {
	t := ArbitraryTarget{Path: path, Operation: Operation{Kind: OpFile}}
	if id, ok := CaptureIdentity(path); ok {
		t.Identity = &id
	}
	if md, err := os.Lstat(path); err == nil && md.IsDir() && !ruleEvidenceLink(md) {
		t.Operation.Kind = OpTree
	}
	return t
}

func CleanArbitrary(paths []string, disposal Disposal, p *CleanProgress) CleanReport {
	items := make([]ArbitraryTarget, len(paths))
	for i, path := range paths {
		items[i] = CaptureArbitraryTarget(path)
	}
	return CleanArbitraryItems(items, disposal, p)
}

func CleanArbitraryItems(items []ArbitraryTarget, disposal Disposal, p *CleanProgress) CleanReport {
	paths := make([]string, len(items))
	for i, t := range items {
		paths[i] = t.Path
	}
	return CleanArbitraryItemsWithSpot(items, disposal, p, SpotCheckInUse(paths))
}

// CleanArbitraryItemsWithSpot disposes arbitrary captured targets using caller-supplied occupancy results.
func CleanArbitraryItemsWithSpot(items []ArbitraryTarget, disposal Disposal, p *CleanProgress, spot map[string]SpotCheck) CleanReport {
	var report CleanReport
	for _, t := range items {
		if p.Cancelled() {
			break
		}
		path := t.Path
		p.Note(path)
		state, known := spot[path]
		if !known || state != SpotClear {
			reason := FailUnverified
			if known && state == SpotBusy {
				reason = FailInUse
			}
			report.Record(path, p.Fail(path, reason))
			continue
		}
		if IsProtected(path) {
			report.Record(path, CleanSkipped)
			continue
		}
		if md, err := os.Lstat(path); err == nil && md.IsDir() != (t.Operation.Kind == OpTree) {
			report.Record(path, p.Fail(path, FailChanged))
			continue
		}
		if t.Identity != nil && !t.Identity.Recheck(path) {
			report.Record(path, p.Fail(path, FailChanged))
			continue
		}
		report.Record(path, Dispose(path, disposal, p))
	}
	return report
}
