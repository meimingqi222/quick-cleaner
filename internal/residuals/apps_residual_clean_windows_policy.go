package residuals

import (
	"context"
	"errors"
	"fmt"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

type windowsResidualCleaner struct {
	pending     func() []uint16
	terminate   func([]string, func(string) bool)
	stopService func(string)
	absent      func(ResidualKind) (bool, bool)
	remove      func(ResidualKind) error
	dispose     func(string, cleaner.Disposal, *cleaner.CleanProgress) cleaner.CleanResult
	wait        func(context.Context, time.Duration)
}

// ParseWindowsPendingRenamePaths retains every nonempty entry, including entries
// after empty rename destinations. Windows can lock either rename endpoint.
func ParseWindowsPendingRenamePaths(words []uint16) map[string]bool {
	out := make(map[string]bool)
	for start := 0; start < len(words); {
		end := start
		for end < len(words) && words[end] != 0 {
			end++
		}
		text := string(utf16.Decode(words[start:end]))
		start = end + 1
		if strings.HasPrefix(text, "*") {
			if i := strings.IndexByte(text, '\\'); i >= 0 {
				text = text[i+1:]
			}
		}
		text = strings.TrimLeft(text, `\`)
		text = strings.TrimPrefix(text, `??\`)
		if path := cleaner.Norm(text); path != "" {
			out[path] = true
		}
	}
	return out
}

func windowsResidualCleanPlan(item ResidualItem) *core.CleanupPlan {
	// EngineRuleRef deep-clones the whole rule bundle; it must only run as a
	// fallback for rule-less items, never unconditionally per item.
	var rule core.RuleRef
	if item.Rule != nil {
		rule = *item.Rule
	} else {
		rule = core.EngineRuleRef()
	}
	op := item.Kind.Operation()
	path, disposal := item.Kind.Path, cleaner.RecycleBin
	if op.Kind == core.OpNative {
		path, disposal = op.Identifier, cleaner.Permanent
	}
	return core.NewCleanupPlan(rule, []core.PlannedTarget{{Path: path, Operation: op, Identity: item.Identity, Disposal: disposal}})
}

func cleanWindowsResidualsWith(ctx context.Context, items []ResidualItem, progress *cleaner.CleanProgress, native windowsResidualCleaner) core.CleanReport {
	var report core.CleanReport
	if progress == nil {
		progress = cleaner.NewCleanProgress(0, 0)
	}
	stop := context.AfterFunc(ctx, progress.RequestCancel)
	defer stop()
	if ctx.Err() != nil || progress.Cancelled() {
		return report
	}
	var origin *rules.RuleSnapshot
	for _, item := range items {
		if item.Rule == nil {
			continue
		}
		if origin == nil {
			origin = item.Rule.Origin()
		}
		if origin != item.Rule.Origin() || item.Rule.Revalidate() != nil {
			for _, rejected := range items {
				report.RecordTarget(windowsResidualFailure(rejected.Kind), progress.Fail(rejected.Kind.DisplayLabel(), cleaner.FailUnverified))
			}
			return report
		}
	}
	locked := ParseWindowsPendingRenamePaths(native.pending())
	plans := make([]*core.CleanupPlan, len(items))
	var scopes []string
	for n, item := range items {
		plans[n] = windowsResidualCleanPlan(item)
		if item.Kind.Type != ResidualFile && item.Kind.Type != ResidualDirectory {
			continue
		}
		if locked[cleaner.Norm(item.Kind.Path)] || cleaner.IsProtectedResidualPath(item.Kind.Path) || plans[n].Validate() != nil {
			continue
		}
		path := item.Kind.Path
		if item.Kind.Type == ResidualFile {
			path = filepath.Dir(path)
		}
		if len(cleaner.Norm(path)) > 3 && !cleaner.IsProtectedResidualPath(path) {
			scopes = append(scopes, cleaner.Norm(path))
		}
	}
	if len(scopes) > 0 && ctx.Err() == nil && !progress.Cancelled() {
		native.terminate(scopes, func(image string) bool {
			if ctx.Err() != nil || progress.Cancelled() {
				return false
			}
			image = cleaner.Norm(image)
			for n, item := range items {
				if item.Kind.Type != ResidualFile && item.Kind.Type != ResidualDirectory {
					continue
				}
				scope := item.Kind.Path
				matches := cleaner.AtOrUnder(image, cleaner.Norm(scope))
				if item.Kind.Type == ResidualFile {
					scope = filepath.Dir(scope)
					matches = image == cleaner.Norm(item.Kind.Path)
				}
				if matches && !cleaner.IsProtectedResidualPath(scope) && !locked[cleaner.Norm(item.Kind.Path)] && plans[n].Validate() == nil {
					return true
				}
			}
			return false
		})
		native.wait(ctx, 250*time.Millisecond)
	}
	for n, item := range items {
		if ctx.Err() != nil || progress.Cancelled() {
			return report
		}
		if item.Kind.Type == ResidualRegistryKey && (item.Source == ResidualService || item.Source == ResidualLikelyService) && plans[n].Validate() == nil {
			if i := strings.LastIndexByte(item.Kind.Path, '\\'); i >= 0 && i+1 < len(item.Kind.Path) {
				native.stopService(item.Kind.Path[i+1:])
			}
		}
	}
	for n, item := range items {
		if ctx.Err() != nil || progress.Cancelled() {
			break
		}
		progress.Note(item.Kind.Path)
		if item.Kind.Type == ResidualSystemExtension {
			report.RecordTarget(windowsResidualFailure(item.Kind), cleaner.CleanSkipped)
			continue
		}
		if (item.Kind.Type == ResidualFile || item.Kind.Type == ResidualDirectory) && locked[cleaner.Norm(item.Kind.Path)] {
			report.Record(item.Kind.Path, cleaner.CleanManualAction)
			continue
		}
		executor := &windowsResidualCleanExecutor{FilesystemExecutor: core.FilesystemExecutor{Progress: progress}, ctx: ctx, plan: plans[n], item: item, native: native}
		outcome := core.ExecuteCapability(plans[n], 0, progress, cleaner.SpotClear, executor)
		if item.Kind.Type != ResidualFile && item.Kind.Type != ResidualDirectory {
			for _, list := range []*[]cleaner.CleanFailure{&outcome.Failed, &outcome.SkippedItems, &outcome.Manual} {
				for n := range *list {
					(*list)[n] = windowsResidualFailure(item.Kind)
				}
			}
		}
		report.Merge(outcome)
	}
	return report
}

func windowsResidualFailure(kind ResidualKind) cleaner.CleanFailure {
	if kind.Type == ResidualFile || kind.Type == ResidualDirectory {
		return cleaner.CleanFailure{Path: kind.Path}
	}
	return cleaner.CleanFailure{ID: kind.DisplayLabel()}
}

type windowsResidualCleanExecutor struct {
	core.FilesystemExecutor
	ctx    context.Context
	plan   *core.CleanupPlan
	item   ResidualItem
	native windowsResidualCleaner
	err    string
}

func (e *windowsResidualCleanExecutor) Supports(t core.PlannedTarget) bool {
	return t.Operation.Kind == core.OpFile || t.Operation.Kind == core.OpTree || t.Operation.Kind == core.OpNative && (e.item.Kind.Type == ResidualRegistryKey || e.item.Kind.Type == ResidualRegistryValue || e.item.Kind.Type == ResidualScheduledTask)
}

// Windows relies on sharing violations and the live-database gate in Dispose;
// the Rust Windows channel deliberately supplies SpotClear rather than probing.
func (*windowsResidualCleanExecutor) RequiresOccupancy() bool { return false }
func (e *windowsResidualCleanExecutor) Prepare(t core.PlannedTarget) (string, error) {
	if e.ctx.Err() != nil {
		return "", e.ctx.Err()
	}
	if t.Operation.Kind != core.OpNative && cleaner.IsProtectedResidualPath(t.Path) {
		return "", errors.New("Protected residual target")
	}
	return "", nil
}
func (e *windowsResidualCleanExecutor) Apply(t core.PlannedTarget) core.CleanReport {
	var report core.CleanReport
	if e.ctx.Err() != nil || e.Progress.Cancelled() {
		report.Record(t.Path, cleaner.CleanSkipped)
		return report
	}
	// Process/service shutdown may run arbitrary application shutdown handlers.
	// Revalidate immediately before applying, not merely before that shutdown.
	if err := e.plan.Validate(); err != nil {
		e.err = err.Error()
		report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailChanged))
		return report
	}
	if t.Operation.Kind != core.OpNative {
		report.Record(t.Path, e.native.dispose(t.Path, t.Disposal, e.Progress))
		return report
	}
	absent, known := e.native.absent(e.item.Kind)
	if !known {
		e.err = "Native state unknown before deletion; refused"
	} else if absent {
		report.Record(t.Path, cleaner.CleanOK)
		return report
	} else {
		if e.ctx.Err() != nil || e.Progress.Cancelled() {
			report.Record(t.Path, cleaner.CleanSkipped)
			return report
		}
		deleteErr := e.native.remove(e.item.Kind)
		absent, known = e.native.absent(e.item.Kind)
		if known && absent {
			report.Record(t.Path, cleaner.CleanOK)
			return report
		}
		e.err = "Native removal did not establish verified absence"
		if deleteErr != nil {
			e.err = fmt.Sprintf("%s: %v", e.err, deleteErr)
		}
	}
	report.Record(t.Path, e.Progress.Fail(t.Path, cleaner.FailUnverified))
	return report
}
func (e *windowsResidualCleanExecutor) Verify(c core.CompletionCondition) rules.Evidence {
	if e.ctx.Err() != nil {
		return rules.Unknown
	}
	if e.item.Kind.Type == ResidualFile || e.item.Kind.Type == ResidualDirectory {
		return core.FilesystemCompletion(c)
	}
	absent, known := e.native.absent(e.item.Kind)
	if !known {
		return rules.Unknown
	}
	if absent {
		return rules.Confirmed
	}
	return rules.Absent
}
func (e *windowsResidualCleanExecutor) FailureReason() string { return e.err }

func windowsResidualWait(ctx context.Context, duration time.Duration) {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
