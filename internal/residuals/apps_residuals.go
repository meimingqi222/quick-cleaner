package residuals

import (
	"crypto/sha256"
	"os"
	"runtime"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

type Confidence uint8

const (
	Possible Confidence = iota
	Certain
)

func (c Confidence) IsCertain() bool { return c == Certain }
func (c Confidence) Label() string   { return c.LabelLang(core.Chinese) }
func (c Confidence) LabelLang(l core.Language) string {
	if c == Certain {
		return core.NewText("确定", "Certain").Get(l)
	}
	return core.NewText("可能", "Possible").Get(l)
}

type ResidualType uint8

const (
	ResidualFile ResidualType = iota
	ResidualDirectory
	ResidualRegistryKey
	ResidualRegistryValue
	ResidualScheduledTask
	ResidualSystemExtension
	ResidualLaunchService
)

// Path is a filesystem path, registry subpath or task name, depending on Type.
type ResidualKind struct {
	Type                   ResidualType
	Path                   string
	Bytes                  uint64
	Root                   AppRegRoot
	Name, TeamID, BundleID string
	ServiceLabel           string
	ServiceHelper          string
	windowsEnvValueHash    [sha256.Size]byte
}

func (k ResidualKind) Size() uint64 {
	if k.Type == ResidualFile || k.Type == ResidualDirectory || k.Type == ResidualLaunchService {
		return k.Bytes
	}
	return 0
}
func (k ResidualKind) Operation() core.Operation {
	switch k.Type {
	case ResidualFile:
		return core.Operation{Kind: core.OpFile}
	case ResidualDirectory:
		return core.Operation{Kind: core.OpTree}
	case ResidualRegistryKey:
		return core.Operation{Kind: core.OpNative, Native: core.RegistryKey, Identifier: k.Root.Label() + `\` + k.Path}
	case ResidualRegistryValue:
		return core.Operation{Kind: core.OpNative, Native: core.RegistryValue, Identifier: k.Root.Label() + `\` + k.Path + " → " + k.Name}
	case ResidualScheduledTask:
		return core.Operation{Kind: core.OpNative, Native: core.ScheduledTask, Identifier: k.Path}
	case ResidualSystemExtension:
		return core.Operation{Kind: core.OpNative, Native: core.SystemExtension, Identifier: k.TeamID + "/" + k.BundleID}
	case ResidualLaunchService:
		return core.Operation{Kind: core.OpNative, Native: core.LaunchService, Identifier: k.ServiceLabel}
	}
	return core.Operation{}
}
func (k ResidualKind) KindLabel() string { return k.KindLabelLang(core.Chinese) }
func (k ResidualKind) KindLabelLang(l core.Language) string {
	return [...]core.Text{core.NewText("文件", "File"), core.NewText("目录", "Directory"), core.NewText("注册表项", "Registry Key"), core.NewText("注册表值", "Registry Value"), core.NewText("计划任务", "Scheduled task"), core.NewText("系统扩展", "System extension"), core.NewText("系统服务", "System service")}[k.Type].Get(l)
}
func (k ResidualKind) DisplayLabel() string {
	switch k.Type {
	case ResidualRegistryKey, ResidualRegistryValue:
		return k.Operation().Identifier
	case ResidualSystemExtension:
		return k.BundleID
	case ResidualLaunchService:
		if k.ServiceLabel != "" {
			return k.ServiceLabel
		}
		return k.Path
	}
	return k.Path
}

type OwnershipEvidence uint8

const (
	EvidenceUnknown OwnershipEvidence = iota
	EvidenceOrphanHeuristic
	EvidenceVendorFamily
	EvidenceNameSlug
	EvidenceDisplayName
	EvidenceDeclaredRule
	EvidenceAssociatedService
	EvidenceExactBundleID
)

type ResidualItem struct {
	registeredOwner      *InstalledApp
	Rule                 *core.RuleRef
	Kind                 ResidualKind
	Confidence           Confidence
	Evidence             OwnershipEvidence
	RequiresConfirmation bool
	Source               ResidualSource
	Identity             *cleaner.TargetIdentity
	HelperIdentity       *cleaner.TargetIdentity
	OwnerBundleID        *string
}

// IsRegisteredRemnant marks a restricted, explicitly reviewed scope while
// the Windows uninstall entry still exists.
func (i ResidualItem) IsRegisteredRemnant() bool { return i.registeredOwner != nil }

func NewResidualItem(k ResidualKind, s ResidualSource, c Confidence) ResidualItem {
	i := ResidualItem{Kind: k, Source: s, Confidence: c}
	if k.Type == ResidualFile || k.Type == ResidualDirectory {
		if id, ok := cleaner.CaptureIdentity(k.Path); ok {
			i.Identity = &id
		}
	}
	return i
}
func CertainResidual(k ResidualKind, s ResidualSource) ResidualItem {
	return NewResidualItem(k, s, Certain)
}
func PossibleResidual(k ResidualKind, s ResidualSource) ResidualItem {
	return NewResidualItem(k, s, Possible)
}
func (i ResidualItem) WithEvidence(e OwnershipEvidence) ResidualItem {
	i.Evidence = e
	return i
}
func (i ResidualItem) ForBundle(id string) ResidualItem {
	i.OwnerBundleID = &id
	if i.Confidence == Certain && i.Evidence == EvidenceUnknown {
		i.Evidence = EvidenceExactBundleID
	}
	return i
}
func (i ResidualItem) Owner() (string, bool) {
	if i.OwnerBundleID == nil || *i.OwnerBundleID == "" {
		return "", false
	}
	return *i.OwnerBundleID, true
}
func (i ResidualItem) Size() uint64 { return i.Kind.Size() }

// ResidualNeedsAuthorization 判断清理该条目是否走提权路径。必须与
// cleanMacResidualsWith 分流到 native.elevated 的谓词保持一致：弹窗徽标与
// 实际清理对「哪些项会弹授权」不能有分歧。
func ResidualNeedsAuthorization(item ResidualItem) bool {
	if item.Kind.Type == ResidualLaunchService {
		return true
	}
	if item.Kind.Type != ResidualFile && item.Kind.Type != ResidualDirectory {
		return false
	}
	return residualUsesPrivilegedRemoval(item, platform.NeedsResidualElevation)
}

// The privileged file adapter only unlinks. A permission probe may change
// how permanent disposal is executed, never which disposal was authorized.
func residualUsesPrivilegedRemoval(item ResidualItem, needsPrivilege func(string) bool) bool {
	return residualDisposal(item) == cleaner.Permanent && residualNeedsElevation(item.Kind.Path, needsPrivilege)
}

func residualNeedsElevation(path string, needsPrivilege func(string) bool) bool {
	return cleaner.IsElevatedResidualTarget(path) || !cleaner.IsProtected(path) && needsPrivilege(path)
}
func (i ResidualItem) DisplayLabel() string { return i.DisplayLabelLang(core.Chinese) }
func (i ResidualItem) DisplayLabelLang(l core.Language) string {
	return "[" + ResidualSourceLabel(i.Source, l) + "] " + i.Kind.DisplayLabel()
}
func residualKey(k ResidualKind) string {
	switch k.Type {
	case ResidualFile, ResidualDirectory:
		return "fs:" + cleaner.Norm(k.Path)
	case ResidualRegistryKey:
		return "key:" + k.Root.Label() + ":" + cleaner.Norm(k.Path)
	case ResidualRegistryValue:
		return "val:" + k.Root.Label() + ":" + cleaner.Norm(k.Path) + ":" + cases.Lower(language.Und).String(k.Name)
	case ResidualScheduledTask:
		return "task:" + cases.Lower(language.Und).String(k.Path)
	case ResidualSystemExtension:
		return "ext:" + k.TeamID + ":" + k.BundleID
	case ResidualLaunchService:
		return "service:" + strings.ToLower(k.ServiceLabel)
	}
	return ""
}
func residualCovers(parent, child ResidualKind) bool {
	switch parent.Type {
	case ResidualDirectory:
		return (child.Type == ResidualFile || child.Type == ResidualDirectory) && cleaner.AtOrUnder(cleaner.Norm(child.Path), cleaner.Norm(parent.Path))
	case ResidualRegistryKey:
		return (child.Type == ResidualRegistryKey || child.Type == ResidualRegistryValue) && parent.Root == child.Root && cleaner.AtOrUnder(cleaner.Norm(child.Path), cleaner.Norm(parent.Path))
	}
	return false
}

// DedupeResiduals returns stable survivors; absorbing children never grants authority.
func DedupeResiduals(items []ResidualItem) []ResidualItem {
	kept := []ResidualItem{}
	positions := map[string]int{}
	for _, i := range items {
		key := residualKey(i.Kind)
		if n, ok := positions[key]; ok {
			manual := i.RequiresConfirmation || kept[n].RequiresConfirmation
			if i.Confidence > kept[n].Confidence || (i.Confidence == kept[n].Confidence && i.Evidence > kept[n].Evidence) {
				kept[n] = i
			}
			kept[n].RequiresConfirmation = manual
		} else {
			positions[key] = len(kept)
			kept = append(kept, i)
		}
	}
	out := []ResidualItem{}
	for n, i := range kept {
		drop := false
		for m, j := range kept {
			if j.RequiresConfirmation && residualCovers(i.Kind, j.Kind) {
				i.RequiresConfirmation = true
			}
			if n != m && residualCovers(j.Kind, i.Kind) {
				drop = true
			}
		}
		if !drop {
			out = append(out, i)
		}
	}
	return out
}

type ResidualOccupancy struct{ Processes, LaunchdLabels []string }

func (o ResidualOccupancy) IsOccupied() bool { return len(o.Processes) > 0 || len(o.LaunchdLabels) > 0 }

type ResidualScope uint8

const (
	ResidualScopeApp ResidualScope = iota
	ResidualScopeOrphanLeftovers
)

type ResidualScanResult struct {
	AppName, AppID string
	Scope          ResidualScope
	Items          []ResidualItem
	TotalFileSize  uint64
	Occupancy      ResidualOccupancy
}

// CleanupPlan is diagnostic only: platform ownership/occupancy checks remain mandatory.
func (r ResidualScanResult) CleanupPlan() *core.CleanupPlan {
	if len(r.Items) == 0 {
		return nil
	}
	rule := core.EngineRuleRef()
	for _, i := range r.Items {
		if i.Rule != nil {
			rule = *i.Rule
			break
		}
	}
	targets := make([]core.PlannedTarget, 0, len(r.Items))
	for _, i := range r.Items {
		op := i.Kind.Operation()
		path, disposal := i.Kind.Path, cleaner.RecycleBin
		if op.Kind == core.OpNative {
			path, disposal = op.Identifier, cleaner.Permanent
		} else if runtime.GOOS == "darwin" {
			disposal = residualDisposal(i)
		}
		targets = append(targets, core.PlannedTarget{Path: path, Operation: op, Identity: i.Identity, Disposal: disposal})
	}
	return core.NewCleanupPlan(rule, targets)
}
func (r ResidualScanResult) DefaultSelection() map[int]struct{} {
	out := map[int]struct{}{}
	for n, i := range r.Items {
		if i.Confidence.IsCertain() && !i.RequiresConfirmation {
			out[n] = struct{}{}
		}
	}
	return out
}
func (r ResidualScanResult) CertainCount() int {
	n := 0
	for _, i := range r.Items {
		if i.Confidence.IsCertain() {
			n++
		}
	}
	return n
}
func AppGoneAfterResidualClean(original, remaining []ResidualItem) bool {
	for _, s := range []ResidualSource{ResidualUninstallEntry, ResidualInstallDir} {
		had, has := false, false
		for _, i := range original {
			had = had || i.Source == s
		}
		for _, i := range remaining {
			has = has || i.Source == s
		}
		if had && !has {
			return true
		}
	}
	return false
}
func DiscoveredProgramFilesAbsent(d AppDiscovery) bool {
	if len(d.ProgramPaths) == 0 {
		return false
	}
	for _, p := range d.ProgramPaths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

type ResidualCleanFollowUp struct {
	RetryItems     []ResidualItem
	RetrySelected  map[int]struct{}
	LeftoverForApp []ResidualItem
}

func FollowUpResidualClean(items []ResidualItem, selected map[int]struct{}, stillPresent func(ResidualItem) bool) ResidualCleanFollowUp {
	out := ResidualCleanFollowUp{RetrySelected: map[int]struct{}{}}
	for n, i := range items {
		if _, ok := selected[n]; !ok {
			out.LeftoverForApp = append(out.LeftoverForApp, i)
		} else if stillPresent(i) {
			out.RetrySelected[len(out.RetryItems)] = struct{}{}
			out.RetryItems = append(out.RetryItems, i)
			out.LeftoverForApp = append(out.LeftoverForApp, i)
		}
	}
	return out
}
