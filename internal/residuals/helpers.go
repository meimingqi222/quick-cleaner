package residuals

import (
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

type ResidualSource = rules.ResidualSource

const (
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

// ResidualSourceLabel returns the localized display label for a ResidualSource value.
func ResidualSourceLabel(s ResidualSource, l core.Language) string {
	return core.ResidualSourceLabel(s, l)
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func member(s string, list []string) bool {
	for _, v := range list {
		if s == v {
			return true
		}
	}
	return false
}
