package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
)

type CleanReport struct {
	PlanExecutions               []PlanExecution
	OK, Skipped                  uint
	SkippedItems, Failed, Manual []cleaner.CleanFailure
	RemainingLive                []cleaner.RemainingLive
	FailInfo                     []cleaner.TargetFailInfo
}

func (r *CleanReport) Record(path string, result cleaner.CleanResult) {
	r.RecordTarget(cleaner.CleanFailure{Path: path}, result)
}

func (r *CleanReport) RecordTarget(target cleaner.CleanFailure, result cleaner.CleanResult) {
	switch result {
	case cleaner.CleanOK:
		r.OK++
	case cleaner.CleanSkipped:
		r.Skipped++
		r.SkippedItems = append(r.SkippedItems, target)
	case cleaner.CleanFailed:
		r.Failed = append(r.Failed, target)
	case cleaner.CleanManualAction:
		r.Manual = append(r.Manual, target)
	}
}

func (r *CleanReport) Merge(other CleanReport) {
	r.PlanExecutions = append(r.PlanExecutions, other.PlanExecutions...)
	r.OK += other.OK
	r.Skipped += other.Skipped
	r.SkippedItems = append(r.SkippedItems, other.SkippedItems...)
	r.Failed = append(r.Failed, other.Failed...)
	r.Manual = append(r.Manual, other.Manual...)
	r.RemainingLive = append(r.RemainingLive, other.RemainingLive...)
	r.FailInfo = append(r.FailInfo, other.FailInfo...)
}

func (r CleanReport) WasSkipped(path string) bool {
	for _, item := range r.SkippedItems {
		if item.Path == path {
			return true
		}
	}
	return false
}

// CleanDirContents empties dir and collects the structured CleanReport.
func CleanDirContents(dir string, p *cleaner.CleanProgress) CleanReport {
	var report CleanReport
	cleaner.CleanDirContents(dir, p, report.RecordTarget)
	return report
}

// EmptyTrash empties the user trash and collects the structured CleanReport.
func EmptyTrash(p *cleaner.CleanProgress) CleanReport {
	var report CleanReport
	cleaner.EmptyTrash(p, report.RecordTarget)
	return report
}
