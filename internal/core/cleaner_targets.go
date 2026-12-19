package core

import (
	"context"
	"log"
	"runtime"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type CleanTarget struct {
	Plans     []*CleanupPlan
	Rule      *RuleRef
	Operation Operation
	Path      string
	RemoveDir bool
	SizeHint  *uint64
	Identity  *cleaner.TargetIdentity
	Disposal  cleaner.Disposal
}

// Selection only carries authority captured during scanning, never new stat data.
func (item ScanItem) CleanTarget() CleanTarget {
	rule := item.Rule
	return CleanTarget{Plans: append([]*CleanupPlan(nil), item.Plans...), Rule: &rule, Operation: item.Operation, Path: item.Path, RemoveDir: item.Operation.RemovesDirectory(), SizeHint: &item.Size, Identity: item.Identity, Disposal: item.Disposal}
}

func MergeCleanTargets(targets []CleanTarget) []CleanTarget {
	var merged []CleanTarget
	positions := map[string]int{}
	for _, t := range targets {
		key := t.Operation.TargetKey(t.Path)
		if i, exists := positions[key]; exists {
			first := &merged[i]
			conflict := first.Operation != t.Operation || first.Disposal != t.Disposal || first.RemoveDir != t.RemoveDir || (first.Identity == nil) != (t.Identity == nil) || first.Identity != nil && !first.Identity.Recheck(first.Path) || t.Identity != nil && !t.Identity.Recheck(t.Path)
			for _, plan := range t.Plans {
				found := false
				for _, existing := range first.Plans {
					if plan == existing {
						found = true
						break
					}
				}
				if !found {
					first.Plans = append(first.Plans, plan)
				}
			}
			if t.Rule != nil {
				if first.Rule == nil {
					copy := *t.Rule
					first.Rule = &copy
				} else {
					combined := first.Rule.Merge(*t.Rule)
					first.Rule = &combined
				}
			}
			if conflict {
				rule := EngineRuleRef()
				if first.Rule != nil {
					rule = *first.Rule
				}
				rule.blocked = "Conflicting selected cleanup policies"
				first.Rule = &rule
			}
		} else {
			t.Plans = append([]*CleanupPlan(nil), t.Plans...)
			if t.Rule != nil {
				copy := *t.Rule
				t.Rule = &copy
			}
			positions[key] = len(merged)
			merged = append(merged, t)
		}
	}
	return merged
}

func CleanTargets(selected []CleanTarget, p *cleaner.CleanProgress) CleanReport {
	targets := MergeCleanTargets(selected)
	paths := make([]string, len(targets))
	var probe []string
	for i, t := range targets {
		paths[i] = t.Path
		if !leafOccupancyGate(t) {
			probe = append(probe, t.Path)
		}
	}
	log.Printf("[删除] 分类清理，共 %d 个目标：%q", len(paths), paths)
	spot := cleaner.SpotCheckInUse(probe)
	var report CleanReport
	trashDone := false
	for _, t := range targets {
		if p.Cancelled() {
			break
		}
		p.Note(t.Path)
		if cleaner.IsManagedAgentWorktree(t.Path) {
			report.Record(t.Path, p.Fail(t.Path, cleaner.FailWorktreeManaged))
			continue
		}
		if IsActiveAntigravityTemp(t.Path) {
			report.Record(t.Path, p.Fail(t.Path, cleaner.FailInUse))
			continue
		}
		if t.Rule != nil {
			if err := t.Rule.Revalidate(); err != nil {
				report.Record(t.Path, p.Fail(t.Path, cleaner.FailUnverified))
				continue
			}
		}
		valid := t.RemoveDir == t.Operation.RemovesDirectory() && t.Operation.ValidateTarget(t.Path, t.RemoveDir)
		for _, plan := range t.Plans {
			if plan == nil || plan.ValidateBinding(t.Path, t.Operation, t.Disposal, t.Identity) != nil {
				valid = false
				break
			}
		}
		if !valid {
			report.Record(t.Path, p.Fail(t.Path, cleaner.FailUnverified))
			continue
		}
		occupancy, known := spot[t.Path]
		switch {
		case leafOccupancyGate(t):
			// Every file is deleted through an exclusive open that refuses a
			// held file; a whole-target verdict would only forfeit the rest.
			occupancy = cleaner.SpotClear
		case recycleUnknownAttempt(t, occupancy):
			// A lock the probe actually found (SpotBusy) still refuses the
			// tree below; only the over-budget "unknown" verdict falls
			// through to the whole-tree Shell move, whose completion step
			// verifies the root is gone.
			occupancy = cleaner.SpotClear
		case !known:
			occupancy = cleaner.SpotUnknown
		}
		if !t.Operation.IsNativeResource() && occupancy != cleaner.SpotClear {
			reason := cleaner.FailUnverified
			if occupancy == cleaner.SpotBusy {
				reason = cleaner.FailInUse
			}
			report.Record(t.Path, p.Fail(t.Path, reason))
			continue
		}
		if t.Operation.Kind == OpTrash {
			if platform.IsVolumeTrash(t.Path) || platform.IsPerDriveTrash(t.Path) {
				report.Merge(CleanDirContents(t.Path, p))
				continue
			}
			if !trashDone {
				report.Merge(EmptyTrash(p))
				trashDone = true
			}
			continue
		}
		// Broken login items stay recoverable: Trash them even when the rule
		// disposal is permanent. Only a direct child of the two LaunchAgents
		// directories qualifies, and only after the occupancy gate above.
		if runtime.GOOS == "darwin" {
			home, _ := platform.UserHome()
			if launchAgentPlist(t.Path, home) {
				if !cleaner.RootIdentityHolds(t.Path, t.Identity) {
					report.Record(t.Path, p.Fail(t.Path, cleaner.FailChanged))
					continue
				}
				report.Record(t.Path, cleaner.RecyclePathWith(t.Path, p, platform.MoveToTrash))
				continue
			}
		}
		var plan *CleanupPlan
		if len(t.Plans) > 0 {
			plan = t.Plans[0]
		} else if t.Rule != nil {
			plan = NewCleanupPlan(*t.Rule, []PlannedTarget{{Path: t.Path, Operation: t.Operation, Identity: t.Identity, Disposal: t.Disposal}})
		}
		index := -1
		if plan != nil {
			for i, target := range plan.targets {
				if target.Operation.TargetKey(target.Path) == t.Operation.TargetKey(t.Path) {
					index = i
					break
				}
			}
		}
		if index < 0 {
			report.Record(t.Path, p.Fail(t.Path, cleaner.FailUnverified))
			continue
		}
		switch t.Operation.Route() {
		case RouteFilesystem:
			report.Merge(ExecuteFilesystemPlan(plan, index, p, occupancy))
		case RouteOwner:
			size := uint64(0)
			if t.SizeHint != nil {
				size = *t.SizeHint
			}
			report.Merge(ExecuteOwnerPlan(plan, index, p, occupancy, size))
		case RouteWorktree:
			report.Merge(ExecuteWorktreePlan(plan, index, p, occupancy))
		case RouteNative:
			size := uint64(0)
			if t.SizeHint != nil {
				size = *t.SizeHint
			}
			report.Merge(ExecuteNativePlan(plan, index, p, size))
		default:
			report.Record(t.Path, p.Fail(t.Path, cleaner.FailUnverified))
		}
	}
	reasons := p.Reasons()
	query := diskindex.NewFSIndexEngine(nil)
	for _, t := range targets {
		info := targetFailInfo(t.Path, report.Failed, reasons)
		if info.FailedLeaves > 0 {
			report.FailInfo = append(report.FailInfo, info)
		}
		if p.Cancelled() || IsVirtualPath(t.Path) {
			continue
		}
		still := false
		for _, list := range [][]cleaner.CleanFailure{report.Failed, report.SkippedItems, report.Manual} {
			for _, f := range list {
				if f.Path == t.Path || f.Path != "" && !t.RemoveDir && cleaner.AtOrUnder(cleaner.Norm(f.Path), cleaner.Norm(t.Path)) {
					still = true
				}
			}
		}
		if still {
			if m, ok := query.MeasurePath(context.Background(), t.Path); ok {
				report.RemainingLive = append(report.RemainingLive, cleaner.RemainingLive{Path: t.Path, Bytes: m.Size, FileCount: m.Files})
			}
		}
	}
	snapshot := p.Snapshot()
	log.Printf("[删除] 完成：目标 ok=%d skipped=%d failed=%d；文件 %d 个 / %s，失败 %d 个", report.OK, report.Skipped, len(report.Failed), snapshot.Files, FmtSize(snapshot.Bytes), snapshot.Failed)
	return report
}

// leafOccupancyGate reports targets whose occupancy is enforced per file by
// platform.RemoveFileExclusive instead of a whole-target probe. Only Windows
// has share modes. Contents and single files qualify because a partly emptied
// cache is still valid. OpTree permanent targets qualify only behind the
// caller-side owner gate (GUI/CLI exclude targets of still-running owners
// before CleanTargets): a partly deleted dependency tree under a running
// project is broken, but a whole-tree probe dead-ends every tree past its
// budget even with the owner gone, while held leaves refuse the exclusive
// open and stay reported.
func leafOccupancyGate(t CleanTarget) bool {
	return runtime.GOOS == "windows" && t.Disposal == cleaner.Permanent &&
		(t.Operation.Kind == OpContents || t.Operation.Kind == OpFile || t.Operation.Kind == OpTree)
}

// recycleUnknownAttempt reports whether an over-budget "unknown" verdict may
// fall through to the whole-tree Shell move for a recycled OpTree. A lock the
// probe actually found (SpotBusy) never qualifies, so recycling keeps its
// known-lock gate and never goes per-file.
func recycleUnknownAttempt(t CleanTarget, occupancy cleaner.SpotCheck) bool {
	return runtime.GOOS == "windows" && t.Operation.Kind == OpTree &&
		t.Disposal == cleaner.RecycleBin && occupancy == cleaner.SpotUnknown
}

func targetFailInfo(path string, failures []cleaner.CleanFailure, reasons map[string]cleaner.FailReason) cleaner.TargetFailInfo {
	info := cleaner.TargetFailInfo{Path: path}
	counts := map[cleaner.FailReason]uint{}
	var errorReason cleaner.FailReason
	for _, failure := range failures {
		if failure.Path == "" || !cleaner.AtOrUnder(cleaner.Norm(failure.Path), cleaner.Norm(path)) {
			continue
		}
		info.FailedLeaves++
		reason, ok := reasons[failure.Path]
		if !ok {
			reason = cleaner.FailOther
		}
		counts[reason]++
		if reason.IsSkipped() {
			info.SkippedLeaves++
		} else if counts[reason] > counts[errorReason] {
			errorReason = reason
		}
		if counts[reason] > counts[info.Reason] {
			info.Reason = reason
		}
	}
	// A majority of skipped leaves must not hide even one real failure.
	if errorReason != "" {
		info.Reason = errorReason
	}
	return info
}

// launchAgentPlist reports a broken-login plist. The extension match is
// case-insensitive; `..` is not resolved, so a path cannot climb into the
// directory. home may be empty when the original user directory is unknown.
func launchAgentPlist(path, home string) bool {
	slash := strings.TrimRight(strings.ReplaceAll(path, `\`, "/"), "/")
	cut := strings.LastIndex(slash, "/")
	if cut <= 0 {
		return false
	}
	base := slash[cut+1:]
	dot := strings.LastIndex(base, ".")
	if dot <= 0 || !strings.EqualFold(base[dot:], ".plist") {
		return false
	}
	parent := slash[:cut]
	if parent == "/Library/LaunchAgents" {
		return true
	}
	if home == "" {
		return false
	}
	root := strings.TrimRight(strings.ReplaceAll(home, `\`, "/"), "/")
	return parent == root+"/Library/LaunchAgents"
}
