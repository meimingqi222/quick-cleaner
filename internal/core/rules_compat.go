package core

import (
	"io/fs"
	"os"

	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

const (
	RuleSchema     uint32 = rules.RuleSchema
	MaxRulePackage        = rules.MaxRulePackage

	Confirmed Evidence = rules.Confirmed
	Absent    Evidence = rules.Absent
	Unknown   Evidence = rules.Unknown

	ResidualUninstallEntry       ResidualSource = rules.ResidualUninstallEntry
	ResidualInstallDir           ResidualSource = rules.ResidualInstallDir
	ResidualEmptyInstallParent   ResidualSource = rules.ResidualEmptyInstallParent
	ResidualVendorRegKey         ResidualSource = rules.ResidualVendorRegKey
	ResidualAppDataDir           ResidualSource = rules.ResidualAppDataDir
	ResidualLikelyAppDataDir     ResidualSource = rules.ResidualLikelyAppDataDir
	ResidualAppSupportDir        ResidualSource = rules.ResidualAppSupportDir
	ResidualStartMenuDir         ResidualSource = rules.ResidualStartMenuDir
	ResidualShortcut             ResidualSource = rules.ResidualShortcut
	ResidualConfigRegKey         ResidualSource = rules.ResidualConfigRegKey
	ResidualLikelyConfigRegKey   ResidualSource = rules.ResidualLikelyConfigRegKey
	ResidualAppPathsEntry        ResidualSource = rules.ResidualAppPathsEntry
	ResidualStartupEntry         ResidualSource = rules.ResidualStartupEntry
	ResidualUserEnvEntry         ResidualSource = rules.ResidualUserEnvEntry
	ResidualService              ResidualSource = rules.ResidualService
	ResidualLikelyService        ResidualSource = rules.ResidualLikelyService
	ResidualFirewallRule         ResidualSource = rules.ResidualFirewallRule
	ResidualRasTrace             ResidualSource = rules.ResidualRasTrace
	ResidualLeakDiagnostics      ResidualSource = rules.ResidualLeakDiagnostics
	ResidualCompatSetting        ResidualSource = rules.ResidualCompatSetting
	ResidualInstallerFolderEntry ResidualSource = rules.ResidualInstallerFolderEntry
	ResidualProgramNameCache     ResidualSource = rules.ResidualProgramNameCache
	ResidualDefaultProgramsEntry ResidualSource = rules.ResidualDefaultProgramsEntry
	ResidualComClass             ResidualSource = rules.ResidualComClass
	ResidualShellExtension       ResidualSource = rules.ResidualShellExtension
	ResidualTaskSource           ResidualSource = rules.ResidualTaskSource
	ResidualPrefetchFile         ResidualSource = rules.ResidualPrefetchFile
	ResidualCrashDump            ResidualSource = rules.ResidualCrashDump
	ResidualUninstallerLeftover  ResidualSource = rules.ResidualUninstallerLeftover
	ResidualCacheDir             ResidualSource = rules.ResidualCacheDir
	ResidualLogDir               ResidualSource = rules.ResidualLogDir
	ResidualPreferenceFile       ResidualSource = rules.ResidualPreferenceFile
	ResidualContainerDir         ResidualSource = rules.ResidualContainerDir
	ResidualApplicationScript    ResidualSource = rules.ResidualApplicationScript
	ResidualRecentDocumentList   ResidualSource = rules.ResidualRecentDocumentList
	ResidualPackageReceipt       ResidualSource = rules.ResidualPackageReceipt
	ResidualLaunchAgent          ResidualSource = rules.ResidualLaunchAgent
	ResidualLaunchDaemon         ResidualSource = rules.ResidualLaunchDaemon
	ResidualDotConfigDir         ResidualSource = rules.ResidualDotConfigDir
	ResidualExtensionSource      ResidualSource = rules.ResidualExtensionSource
	ResidualOther                ResidualSource = rules.ResidualOther
)

type (
	PathOperation              = rules.PathOperation
	DirectoryRoot              = rules.DirectoryRoot
	VersionRoot                = rules.VersionRoot
	VersionPlatform            = rules.VersionPlatform
	SourceAction               = rules.SourceAction
	SourceCompletion           = rules.SourceCompletion
	RuleSafety                 = rules.RuleSafety
	RuleGroup                  = rules.RuleGroup
	ResidualSource             = rules.ResidualSource
	Shell                      = rules.Shell
	RuleBundle                 = rules.RuleBundle
	RuleDefinition             = rules.RuleDefinition
	ProviderPolicy             = rules.ProviderPolicy
	CategoryPolicy             = rules.CategoryPolicy
	PathRule                   = rules.PathRule
	Layout                     = rules.Layout
	LayoutChild                = rules.LayoutChild
	ResidualLocation           = rules.ResidualLocation
	AppDataAlias               = rules.AppDataAlias
	BuildMarker                = rules.BuildMarker
	DirectoryRule              = rules.DirectoryRule
	Selection                  = rules.Selection
	CatalogPolicy              = rules.CatalogPolicy
	LeafPolicy                 = rules.LeafPolicy
	LogPolicy                  = rules.LogPolicy
	VersionLayout              = rules.VersionLayout
	LockPolicy                 = rules.LockPolicy
	DownloadPolicy             = rules.DownloadPolicy
	ScriptUninstaller          = rules.ScriptUninstaller
	BinaryUninstaller          = rules.BinaryUninstaller
	RegisteredUninstallWarning = rules.RegisteredUninstallWarning
	SourceInstallRule          = rules.SourceInstallRule
	RuleSnapshot               = rules.RuleSnapshot
	Evidence                   = rules.Evidence
	Condition                  = rules.Condition
	Probe                      = rules.Probe
	Variable                   = rules.Variable
	Resolution                 = rules.Resolution
	VariableValues             = rules.VariableValues
)

// ResidualSourceLabel returns the localized display label for a ResidualSource value.
func ResidualSourceLabel(s ResidualSource, l Language) string {
	zh, en := s.LabelText()
	return NewText(zh, en).Get(l)
}

func CurrentRules() (*RuleSnapshot, error) { return rules.CurrentRules() }
func RuleList(id, key string) []string     { return rules.RuleList(id, key) }
func RuleNumber(id, key string) uint64     { return rules.RuleNumber(id, key) }
func LoadRuleDirectory(path string, sequence uint64) (RuleBundle, error) {
	return rules.LoadRuleDirectory(path, sequence)
}
func LoadRuleBundle(source fs.FS, sequence uint64) (RuleBundle, error) {
	return rules.LoadRuleBundle(source, sequence)
}
func ParseRuleBundle(data []byte) (RuleBundle, error)  { return rules.ParseRuleBundle(data) }
func RuleRelative(s string) bool                       { return rules.RuleRelative(s) }
func ValidateRuleDeclarations(r *RuleDefinition) error { return rules.ValidateRuleDeclarations(r) }
func ConfinedRuleFile(root, target string) (bool, error) {
	return rules.ConfinedRuleFile(root, target)
}
func ConfinedRulePath(root, target string) (bool, error) {
	return rules.ConfinedRulePath(root, target)
}
func JSONPointer(v any, p string) (any, bool)      { return rules.JSONPointer(v, p) }
func ReadRuleEvidence(path string) ([]byte, error) { return rules.ReadRuleEvidence(path) }
func ValidateRuleTemplate(s string, v map[string]Variable) error {
	return rules.ValidateRuleTemplate(s, v)
}
func ValidateRuleVariables(v map[string]Variable) ([]string, error) {
	return rules.ValidateRuleVariables(v)
}
func ExpandRulePaths(template string, values VariableValues) ([]string, error) {
	return rules.ExpandRulePaths(template, values)
}
func EvaluateRuleVariables(vars map[string]Variable, root string) VariableValues {
	return rules.EvaluateRuleVariables(vars, root)
}

func confinedRulePath(root, target string, fileOnly bool, lstat func(string) (os.FileInfo, error), eval func(string) (string, error)) (bool, error) {
	return rules.ConfinedRulePathWith(root, target, fileOnly, lstat, eval)
}
func jsonPointer(v any, p string) (any, bool)        { return rules.JSONPointer(v, p) }
func readRuleEvidence(path string) ([]byte, error)   { return rules.ReadRuleEvidence(path) }
func ruleName(s string) bool                         { return rules.ValidRuleName(s) }
func validateOwnerProcesses(r *RuleDefinition) error { return rules.ValidateOwnerProcesses(r) }
