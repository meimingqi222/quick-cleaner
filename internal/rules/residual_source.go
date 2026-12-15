package rules

type ResidualSource string

const (
	ResidualUninstallEntry       ResidualSource = "UninstallEntry"
	ResidualInstallDir           ResidualSource = "InstallDir"
	ResidualEmptyInstallParent   ResidualSource = "EmptyInstallParent"
	ResidualVendorRegKey         ResidualSource = "VendorRegKey"
	ResidualAppDataDir           ResidualSource = "AppDataDir"
	ResidualLikelyAppDataDir     ResidualSource = "LikelyAppDataDir"
	ResidualAppSupportDir        ResidualSource = "AppSupportDir"
	ResidualStartMenuDir         ResidualSource = "StartMenuDir"
	ResidualShortcut             ResidualSource = "Shortcut"
	ResidualConfigRegKey         ResidualSource = "ConfigRegKey"
	ResidualLikelyConfigRegKey   ResidualSource = "LikelyConfigRegKey"
	ResidualAppPathsEntry        ResidualSource = "AppPathsEntry"
	ResidualStartupEntry         ResidualSource = "StartupEntry"
	ResidualUserEnvEntry         ResidualSource = "UserEnvEntry"
	ResidualService              ResidualSource = "Service"
	ResidualLikelyService        ResidualSource = "LikelyService"
	ResidualFirewallRule         ResidualSource = "FirewallRule"
	ResidualRasTrace             ResidualSource = "RasTrace"
	ResidualLeakDiagnostics      ResidualSource = "LeakDiagnostics"
	ResidualCompatSetting        ResidualSource = "CompatSetting"
	ResidualInstallerFolderEntry ResidualSource = "InstallerFolderEntry"
	ResidualProgramNameCache     ResidualSource = "ProgramNameCache"
	ResidualDefaultProgramsEntry ResidualSource = "DefaultProgramsEntry"
	ResidualComClass             ResidualSource = "ComClass"
	ResidualShellExtension       ResidualSource = "ShellExtension"
	ResidualTaskSource           ResidualSource = "ScheduledTask"
	ResidualPrefetchFile         ResidualSource = "PrefetchFile"
	ResidualCrashDump            ResidualSource = "CrashDump"
	ResidualUninstallerLeftover  ResidualSource = "UninstallerLeftover"
	ResidualCacheDir             ResidualSource = "CacheDir"
	ResidualLogDir               ResidualSource = "LogDir"
	ResidualPreferenceFile       ResidualSource = "PreferenceFile"
	ResidualContainerDir         ResidualSource = "ContainerDir"
	ResidualApplicationScript    ResidualSource = "ApplicationScript"
	ResidualRecentDocumentList   ResidualSource = "RecentDocumentList"
	ResidualPackageReceipt       ResidualSource = "PackageReceipt"
	ResidualLaunchAgent          ResidualSource = "LaunchAgent"
	ResidualLaunchDaemon         ResidualSource = "LaunchDaemon"
	ResidualDotConfigDir         ResidualSource = "DotConfigDir"
	ResidualExtensionSource      ResidualSource = "SystemExtension"
	ResidualOther                ResidualSource = "Other"
)

type residualSourceLabel struct{ zh, en string }

var residualSourceText = map[ResidualSource]residualSourceLabel{
	ResidualUninstallEntry: {"卸载登记项", "Uninstall entry"}, ResidualInstallDir: {"安装目录", "Install directory"}, ResidualEmptyInstallParent: {"空的安装父目录", "Empty install parent"}, ResidualVendorRegKey: {"厂商配置项", "Vendor registry key"}, ResidualAppDataDir: {"应用数据目录", "App data directory"}, ResidualLikelyAppDataDir: {"疑似应用数据目录", "Likely app data directory"}, ResidualAppSupportDir: {"应用支持目录", "Application Support directory"}, ResidualStartMenuDir: {"开始菜单目录", "Start menu folder"}, ResidualShortcut: {"快捷方式", "Shortcut"}, ResidualConfigRegKey: {"配置注册表项", "Config registry key"}, ResidualLikelyConfigRegKey: {"疑似配置注册表项", "Likely config registry key"}, ResidualAppPathsEntry: {"App Paths 登记", "App Paths entry"}, ResidualStartupEntry: {"开机启动项", "Startup entry"}, ResidualUserEnvEntry: {"用户环境变量", "User environment variable"}, ResidualService: {"服务", "Service"}, ResidualLikelyService: {"疑似服务", "Likely service"}, ResidualFirewallRule: {"防火墙规则", "Firewall rule"}, ResidualRasTrace: {"RAS 跟踪记录", "RAS tracing entry"}, ResidualLeakDiagnostics: {"内存泄漏诊断记录", "Leak diagnostics entry"}, ResidualCompatSetting: {"兼容性设置", "Compatibility setting"}, ResidualInstallerFolderEntry: {"安装器目录登记", "Installer folder entry"}, ResidualProgramNameCache: {"程序名缓存", "Program name cache"}, ResidualDefaultProgramsEntry: {"默认程序登记", "Default programs entry"}, ResidualComClass: {"COM 组件", "COM class"}, ResidualShellExtension: {"右键菜单/外壳扩展", "Shell extension"}, ResidualTaskSource: {"计划任务", "Scheduled task"}, ResidualPrefetchFile: {"Prefetch 预读取", "Prefetch file"}, ResidualCrashDump: {"崩溃转储", "Crash dump"}, ResidualUninstallerLeftover: {"卸载器残骸", "Uninstaller leftover"}, ResidualCacheDir: {"缓存目录", "Cache directory"}, ResidualLogDir: {"日志目录", "Log directory"}, ResidualPreferenceFile: {"偏好设置文件", "Preference file"}, ResidualContainerDir: {"沙盒容器", "Sandbox container"}, ResidualApplicationScript: {"应用脚本目录", "Application scripts"}, ResidualRecentDocumentList: {"最近使用记录", "Recent document list"}, ResidualPackageReceipt: {"安装收据", "Package receipt"}, ResidualLaunchAgent: {"登录启动项", "Launch agent"}, ResidualLaunchDaemon: {"系统守护进程", "Launch daemon"}, ResidualDotConfigDir: {"配置目录", "Dotfile config directory"}, ResidualExtensionSource: {"系统扩展（需在系统设置中关闭）", "System extension (turn off in System Settings)"}, ResidualOther: {"其他残留", "Other residual"},
}

// Label returns the default Chinese display label for the residual source.
func (s ResidualSource) Label() string { return residualSourceText[s].zh }

// LabelText returns the localized (zh, en) display labels for the residual source.
func (s ResidualSource) LabelText() (zh, en string) {
	t := residualSourceText[s]
	return t.zh, t.en
}
