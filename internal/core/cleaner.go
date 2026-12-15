package core

type CleanReport struct {
	PlanExecutions               []PlanExecution
	OK, Skipped                  uint
	SkippedItems, Failed, Manual []CleanFailure
	RemainingLive                []RemainingLive
	FailInfo                     []TargetFailInfo
}

func (r *CleanReport) Record(path string, result CleanResult) {
	r.RecordTarget(CleanFailure{Path: path}, result)
}

func (r *CleanReport) RecordTarget(target CleanFailure, result CleanResult) {
	switch result {
	case CleanOK:
		r.OK++
	case CleanSkipped:
		r.Skipped++
		r.SkippedItems = append(r.SkippedItems, target)
	case CleanFailed:
		r.Failed = append(r.Failed, target)
	case CleanManualAction:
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
