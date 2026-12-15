package residuals

import (
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

type ResidualSource = core.ResidualSource

const (
	ResidualUninstallEntry       ResidualSource = core.ResidualUninstallEntry
	ResidualInstallDir           ResidualSource = core.ResidualInstallDir
	ResidualEmptyInstallParent   ResidualSource = core.ResidualEmptyInstallParent
	ResidualVendorRegKey         ResidualSource = core.ResidualVendorRegKey
	ResidualAppDataDir           ResidualSource = core.ResidualAppDataDir
	ResidualLikelyAppDataDir     ResidualSource = core.ResidualLikelyAppDataDir
	ResidualAppSupportDir        ResidualSource = core.ResidualAppSupportDir
	ResidualStartMenuDir         ResidualSource = core.ResidualStartMenuDir
	ResidualShortcut             ResidualSource = core.ResidualShortcut
	ResidualConfigRegKey         ResidualSource = core.ResidualConfigRegKey
	ResidualLikelyConfigRegKey   ResidualSource = core.ResidualLikelyConfigRegKey
	ResidualAppPathsEntry        ResidualSource = core.ResidualAppPathsEntry
	ResidualStartupEntry         ResidualSource = core.ResidualStartupEntry
	ResidualUserEnvEntry         ResidualSource = core.ResidualUserEnvEntry
	ResidualService              ResidualSource = core.ResidualService
	ResidualLikelyService        ResidualSource = core.ResidualLikelyService
	ResidualFirewallRule         ResidualSource = core.ResidualFirewallRule
	ResidualRasTrace             ResidualSource = core.ResidualRasTrace
	ResidualLeakDiagnostics      ResidualSource = core.ResidualLeakDiagnostics
	ResidualCompatSetting        ResidualSource = core.ResidualCompatSetting
	ResidualInstallerFolderEntry ResidualSource = core.ResidualInstallerFolderEntry
	ResidualProgramNameCache     ResidualSource = core.ResidualProgramNameCache
	ResidualDefaultProgramsEntry ResidualSource = core.ResidualDefaultProgramsEntry
	ResidualComClass             ResidualSource = core.ResidualComClass
	ResidualShellExtension       ResidualSource = core.ResidualShellExtension
	ResidualTaskSource           ResidualSource = core.ResidualTaskSource
	ResidualPrefetchFile         ResidualSource = core.ResidualPrefetchFile
	ResidualCrashDump            ResidualSource = core.ResidualCrashDump
	ResidualUninstallerLeftover  ResidualSource = core.ResidualUninstallerLeftover
	ResidualCacheDir             ResidualSource = core.ResidualCacheDir
	ResidualLogDir               ResidualSource = core.ResidualLogDir
	ResidualPreferenceFile       ResidualSource = core.ResidualPreferenceFile
	ResidualContainerDir         ResidualSource = core.ResidualContainerDir
	ResidualApplicationScript    ResidualSource = core.ResidualApplicationScript
	ResidualRecentDocumentList   ResidualSource = core.ResidualRecentDocumentList
	ResidualPackageReceipt       ResidualSource = core.ResidualPackageReceipt
	ResidualLaunchAgent          ResidualSource = core.ResidualLaunchAgent
	ResidualLaunchDaemon         ResidualSource = core.ResidualLaunchDaemon
	ResidualDotConfigDir         ResidualSource = core.ResidualDotConfigDir
	ResidualExtensionSource      ResidualSource = core.ResidualExtensionSource
	ResidualOther                ResidualSource = core.ResidualOther
)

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
