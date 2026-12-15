package core

import (
	"errors"
	"fmt"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

type StepStatus string

const (
	StepSucceeded StepStatus = "succeeded"
	StepFailed    StepStatus = "failed"
	StepBlocked   StepStatus = "blocked"
	StepUnknown   StepStatus = "unknown"
	StepCancelled StepStatus = "cancelled"
)

type StepResult struct {
	Step   PlanStep   `json:"step"`
	Status StepStatus `json:"status"`
	Reason string     `json:"reason,omitempty"`
}
type PlanExecution struct {
	RuleID      string       `json:"rule_id"`
	RuleVersion uint32       `json:"rule_version"`
	Schema      uint32       `json:"schema"`
	Sequence    uint64       `json:"sequence"`
	Target      int          `json:"target"`
	Steps       []StepResult `json:"steps"`
}

// Only capability-owned executors can supply these methods. A rule declaration
// describes a target, never an executable callback or dependency ordering.
// PlanExecutor defines the capability-owned execution hooks invoked by ExecuteCapability.
type PlanExecutor interface {
	Supports(PlannedTarget) bool
	RequiresOccupancy() bool
	Prepare(PlannedTarget) (string, error)
	Effective(PlanAction, PlannedTarget) PlanAction
	Apply(PlannedTarget) CleanReport
	Verify(CompletionCondition) rules.Evidence
	FailureReason() string
	Unregister(PlannedTarget, string) error
	Source(rules.SourceAction) error
}

// ExecuteCapability executes one target entry of plan through a capability-owned PlanExecutor.
func ExecuteCapability(plan *CleanupPlan, index int, p *cleaner.CleanProgress, occupancy cleaner.SpotCheck, capability PlanExecutor) CleanReport {
	var report CleanReport
	if index < 0 || index >= len(plan.targets) {
		report.RecordTarget(cleaner.CleanFailure{ID: fmt.Sprintf("plan:%s:target:%d", plan.rule.id, index)}, cleaner.CleanFailed)
		return report
	}
	target := plan.targets[index]
	o := plan.rule.observation
	execution := PlanExecution{RuleID: plan.rule.id, RuleVersion: o.RuleVersion, Schema: o.Schema, Sequence: o.Sequence, Target: index}
	dependencyFailed := false
	for _, step := range plan.Steps() {
		if step.Target != index {
			continue
		}
		step.Action = capability.Effective(step.Action, target)
		status, reason := StepSucceeded, ""
		switch {
		case dependencyFailed:
			status, reason = StepBlocked, "Dependency did not succeed"
		case p.Cancelled():
			status, reason = StepCancelled, "Cancelled before step"
		default:
			switch step.Action.Kind {
			case "revalidate":
				supported := capability.Supports(target) && (target.Operation.Kind == OpOfficialUninstall || target.Operation.ValidateTarget(target.Path, target.Operation.Kind != OpContents))
				if capability.RequiresOccupancy() && occupancy != cleaner.SpotClear {
					status, reason = StepBlocked, "Target occupancy is busy or unconfirmed"
					if occupancy == cleaner.SpotUnknown {
						status = StepUnknown
					}
				} else if !supported {
					status, reason = StepBlocked, "Operation requires its native capability executor"
				} else if err := plan.Validate(); err != nil {
					status, reason = StepBlocked, err.Error()
				} else if note, err := capability.Prepare(target); err != nil {
					status, reason = StepBlocked, err.Error()
				} else {
					reason = note
				}
			case "apply":
				report = capability.Apply(target)
				if len(report.Failed) > 0 {
					status, reason = StepFailed, capability.FailureReason()
					if reason == "" {
						reason = "Cleanup reported a failure"
					}
				} else if len(report.SkippedItems) > 0 || len(report.Manual) > 0 {
					status, reason = StepBlocked, "Cleanup skipped or requires manual action"
				}
			case "verify":
				if step.Action.Condition == nil {
					status, reason = StepUnknown, "Missing completion condition"
					break
				}
				switch capability.Verify(*step.Action.Condition) {
				case rules.Confirmed:
				case rules.Absent:
					status, reason = StepFailed, "Cleanup completion condition is not met"
				default:
					status, reason = StepUnknown, "Cleanup completion could not be confirmed"
				}
			case "unregister_worktree":
				if err := capability.Unregister(target, step.Action.Registration); err != nil {
					status, reason = StepFailed, err.Error()
				}
			case "source_lifecycle":
				var validation error
				if step.Action.Action == "revalidate" {
					if !capability.Supports(target) {
						validation = errors.New("Unsupported source operation")
					} else if plan.installation == nil {
						validation = errors.New("Missing captured installation instance")
					} else {
						validation = plan.Validate()
					}
				}
				if validation != nil {
					status, reason = StepBlocked, validation.Error()
				} else if err := capability.Source(step.Action.Action); err != nil {
					status, reason = StepFailed, err.Error()
				}
			default:
				status, reason = StepBlocked, "Unknown capability action"
			}
		}
		dependencyFailed = dependencyFailed || status != StepSucceeded
		execution.Steps = append(execution.Steps, StepResult{Step: step, Status: status, Reason: reason})
	}
	if dependencyFailed && len(report.Failed) == 0 && len(report.SkippedItems) == 0 && len(report.Manual) == 0 {
		report.OK = 0
		if p.Cancelled() {
			report.Record(target.Path, cleaner.CleanSkipped)
		} else {
			reason, exists := p.Reason(target.Path)
			if !exists {
				reason = cleaner.FailUnverified
			}
			report.Record(target.Path, p.Fail(target.Path, reason))
		}
	}
	report.PlanExecutions = append(report.PlanExecutions, execution)
	return report
}

// FilesystemExecutor provides default PlanExecutor behavior for filesystem targets.
type FilesystemExecutor struct{ Progress *cleaner.CleanProgress }

func (e FilesystemExecutor) Supports(t PlannedTarget) bool {
	return (t.Operation.Kind == OpFile || t.Operation.Kind == OpTree || t.Operation.Kind == OpContents) && (t.Operation.Kind != OpContents || t.Disposal == cleaner.Permanent)
}
func (FilesystemExecutor) RequiresOccupancy() bool                            { return true }
func (FilesystemExecutor) Prepare(PlannedTarget) (string, error)              { return "", nil }
func (FilesystemExecutor) Effective(a PlanAction, _ PlannedTarget) PlanAction { return a }
func (e FilesystemExecutor) Apply(t PlannedTarget) CleanReport {
	if t.Operation.Kind == OpContents {
		return CleanDirContents(t.Path, e.Progress)
	}
	var report CleanReport
	report.Record(t.Path, cleaner.Dispose(t.Path, t.Disposal, e.Progress))
	return report
}
func (FilesystemExecutor) Verify(c CompletionCondition) rules.Evidence {
	return FilesystemCompletion(c)
}
func (FilesystemExecutor) FailureReason() string { return "" }
func (FilesystemExecutor) Unregister(PlannedTarget, string) error {
	return errors.New("Step requires its worktree capability executor")
}
func (FilesystemExecutor) Source(rules.SourceAction) error {
	return errors.New("Step requires its source capability executor")
}

func ExecuteFilesystemPlan(plan *CleanupPlan, index int, p *cleaner.CleanProgress, occupancy cleaner.SpotCheck) CleanReport {
	return ExecuteCapability(plan, index, p, occupancy, FilesystemExecutor{Progress: p})
}

type ownerExecutor struct {
	FilesystemExecutor
	owner    *preparedOwner
	fallback bool
	sizeHint uint64
	error    string
}

func (e *ownerExecutor) Supports(t PlannedTarget) bool {
	return (t.Operation.Kind == OpGo || t.Operation.Kind == OpPnpm) && t.Disposal == cleaner.Permanent
}
func (e *ownerExecutor) Prepare(t PlannedTarget) (string, error) {
	e.owner = prepareOwner(t.Path, t.Operation)
	e.fallback = e.owner == nil
	if e.fallback {
		return "Owner preflight unavailable or scope mismatched; using authorized contents cleanup", nil
	}
	return "", nil
}
func (e *ownerExecutor) Effective(a PlanAction, t PlannedTarget) PlanAction {
	if !e.fallback {
		return a
	}
	if a.Kind == "apply" {
		op := Operation{Kind: OpContents}
		return PlanAction{Kind: "apply", Operation: &op}
	}
	if a.Kind == "verify" {
		condition := CompletionCondition{Kind: "contents_empty", Path: t.Path}
		return PlanAction{Kind: "verify", Condition: &condition}
	}
	return a
}
func (e *ownerExecutor) Apply(t PlannedTarget) CleanReport {
	var report CleanReport
	if !cleaner.RootIdentityHolds(t.Path, t.Identity) || cleaner.IsProtected(t.Path) {
		e.error = "Target identity or protection changed during owner preflight"
		report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailChanged))
		return report
	}
	if e.fallback {
		return CleanDirContents(t.Path, e.Progress)
	}
	if err := e.owner.apply(); err != nil {
		e.error = err.Error()
		report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailOther))
	} else {
		report.Record(t.Path, cleaner.CleanOK)
	}
	return report
}
func (e *ownerExecutor) Verify(c CompletionCondition) rules.Evidence {
	if e.fallback {
		return FilesystemCompletion(c)
	}
	evidence := e.owner.completion()
	if evidence == rules.Confirmed {
		e.Progress.Files.Add(1)
		e.Progress.Bytes.Add(e.sizeHint)
	}
	return evidence
}
func (e *ownerExecutor) FailureReason() string { return e.error }
func ExecuteOwnerPlan(plan *CleanupPlan, index int, p *cleaner.CleanProgress, occupancy cleaner.SpotCheck, sizeHint uint64) CleanReport {
	return ExecuteCapability(plan, index, p, occupancy, &ownerExecutor{FilesystemExecutor: FilesystemExecutor{Progress: p}, sizeHint: sizeHint})
}

type nativeExecutor struct {
	FilesystemExecutor
	sizeHint      uint64
	layersDeleted bool
	error         string
}

func (*nativeExecutor) Supports(t PlannedTarget) bool {
	return (t.Operation.Kind == OpDocker || t.Operation.Kind == OpBrew || t.Operation.Kind == OpSnapshot) && t.Disposal == cleaner.Permanent
}
func (*nativeExecutor) RequiresOccupancy() bool { return false }
func (e *nativeExecutor) Apply(t PlannedTarget) CleanReport {
	var report CleanReport
	var err error
	switch t.Operation.Kind {
	case OpDocker:
		e.layersDeleted, err = removeDockerImageAction(t.Operation.Reference)
	case OpBrew:
		err = brewCleanupAction()
	case OpSnapshot:
		if !removeSnapshotAction(t.Operation.Name) {
			err = errors.New("Native operation failed or unavailable")
		}
	default:
		err = errors.New("Native operation failed or unavailable")
	}
	if err != nil {
		e.error = err.Error()
		report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailOther))
	} else {
		report.Record(t.Path, cleaner.CleanOK)
	}
	return report
}
func (e *nativeExecutor) Verify(c CompletionCondition) rules.Evidence {
	evidence := rules.Unknown
	switch c.Kind {
	case "docker_reference_absent":
		evidence = dockerReferenceAbsence(c.Reference)
	case "snapshot_absent":
		evidence = snapshotAbsence(c.Name)
	case "brew_preview_empty":
		evidence = brewCleanupCompletion()
	}
	if evidence == rules.Confirmed {
		if c.Kind == "brew_preview_empty" {
			recordBrewCleanup()
		}
		e.Progress.Files.Add(1)
		if c.Kind == "brew_preview_empty" || c.Kind == "docker_reference_absent" && e.layersDeleted {
			e.Progress.Bytes.Add(e.sizeHint)
		}
	}
	return evidence
}
func (e *nativeExecutor) FailureReason() string { return e.error }

func ExecuteNativePlan(plan *CleanupPlan, index int, p *cleaner.CleanProgress, sizeHint uint64) CleanReport {
	return ExecuteCapability(plan, index, p, cleaner.SpotUnknown, &nativeExecutor{FilesystemExecutor: FilesystemExecutor{Progress: p}, sizeHint: sizeHint})
}

type registeredExecutor struct {
	FilesystemExecutor
	run        func() error
	completion func(CompletionCondition) rules.Evidence
	error      string
}

func (*registeredExecutor) Supports(t PlannedTarget) bool {
	return t.Operation.Kind == OpOfficialUninstall && t.Disposal == cleaner.Permanent
}
func (*registeredExecutor) RequiresOccupancy() bool { return false }
func (e *registeredExecutor) Apply(t PlannedTarget) CleanReport {
	var report CleanReport
	if err := e.run(); err != nil {
		e.error = err.Error()
		report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailOther))
	} else {
		report.Record(t.Path, cleaner.CleanOK)
	}
	return report
}
func (e *registeredExecutor) Verify(c CompletionCondition) rules.Evidence { return e.completion(c) }
func (e *registeredExecutor) FailureReason() string                       { return e.error }

func ExecuteRegisteredPlan(plan *CleanupPlan, index int, p *cleaner.CleanProgress, run func() error, verify func(CompletionCondition) rules.Evidence) CleanReport {
	return ExecuteCapability(plan, index, p, cleaner.SpotUnknown, &registeredExecutor{FilesystemExecutor: FilesystemExecutor{Progress: p}, run: run, completion: verify})
}

type sourceExecutor struct {
	FilesystemExecutor
	run       func(rules.SourceAction) error
	lifecycle bool
}

func (e *sourceExecutor) Supports(t PlannedTarget) bool {
	return e.lifecycle && t.Operation.Kind == OpOfficialUninstall && t.Disposal == cleaner.Permanent
}
func (*sourceExecutor) RequiresOccupancy() bool                  { return false }
func (e *sourceExecutor) Source(action rules.SourceAction) error { return e.run(action) }

func ExecuteSourcePlan(plan *CleanupPlan, index int, p *cleaner.CleanProgress, run func(rules.SourceAction) error) CleanReport {
	definition := plan.rule.snapshot.Definition(plan.rule.id)
	return ExecuteCapability(plan, index, p, cleaner.SpotUnknown, &sourceExecutor{FilesystemExecutor: FilesystemExecutor{Progress: p}, run: run, lifecycle: definition != nil && definition.App != nil})
}

func ExecutionResult(report CleanReport) error {
	steps := 0
	for _, execution := range report.PlanExecutions {
		for _, step := range execution.Steps {
			steps++
			if step.Status != StepSucceeded {
				return fmt.Errorf("Capability step %s: %s", step.Status, step.Reason)
			}
		}
	}
	if steps == 0 {
		return errors.New("No capability execution was reported")
	}
	if len(report.Failed) > 0 || len(report.SkippedItems) > 0 || len(report.Manual) > 0 {
		return errors.New("Capability reported incomplete cleanup")
	}
	return nil
}
