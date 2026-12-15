package core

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

var residualSourceText = map[ResidualSource]Text{
	ResidualUninstallEntry: NewText("卸载登记项", "Uninstall entry"), ResidualInstallDir: NewText("安装目录", "Install directory"), ResidualEmptyInstallParent: NewText("空的安装父目录", "Empty install parent"), ResidualVendorRegKey: NewText("厂商配置项", "Vendor registry key"), ResidualAppDataDir: NewText("应用数据目录", "App data directory"), ResidualLikelyAppDataDir: NewText("疑似应用数据目录", "Likely app data directory"), ResidualAppSupportDir: NewText("应用支持目录", "Application Support directory"), ResidualStartMenuDir: NewText("开始菜单目录", "Start menu folder"), ResidualShortcut: NewText("快捷方式", "Shortcut"), ResidualConfigRegKey: NewText("配置注册表项", "Config registry key"), ResidualLikelyConfigRegKey: NewText("疑似配置注册表项", "Likely config registry key"), ResidualAppPathsEntry: NewText("App Paths 登记", "App Paths entry"), ResidualStartupEntry: NewText("开机启动项", "Startup entry"), ResidualUserEnvEntry: NewText("用户环境变量", "User environment variable"), ResidualService: NewText("服务", "Service"), ResidualLikelyService: NewText("疑似服务", "Likely service"), ResidualFirewallRule: NewText("防火墙规则", "Firewall rule"), ResidualRasTrace: NewText("RAS 跟踪记录", "RAS tracing entry"), ResidualLeakDiagnostics: NewText("内存泄漏诊断记录", "Leak diagnostics entry"), ResidualCompatSetting: NewText("兼容性设置", "Compatibility setting"), ResidualInstallerFolderEntry: NewText("安装器目录登记", "Installer folder entry"), ResidualProgramNameCache: NewText("程序名缓存", "Program name cache"), ResidualDefaultProgramsEntry: NewText("默认程序登记", "Default programs entry"), ResidualComClass: NewText("COM 组件", "COM class"), ResidualShellExtension: NewText("右键菜单/外壳扩展", "Shell extension"), ResidualTaskSource: NewText("计划任务", "Scheduled task"), ResidualPrefetchFile: NewText("Prefetch 预读取", "Prefetch file"), ResidualCrashDump: NewText("崩溃转储", "Crash dump"), ResidualUninstallerLeftover: NewText("卸载器残骸", "Uninstaller leftover"), ResidualCacheDir: NewText("缓存目录", "Cache directory"), ResidualLogDir: NewText("日志目录", "Log directory"), ResidualPreferenceFile: NewText("偏好设置文件", "Preference file"), ResidualContainerDir: NewText("沙盒容器", "Sandbox container"), ResidualApplicationScript: NewText("应用脚本目录", "Application scripts"), ResidualRecentDocumentList: NewText("最近使用记录", "Recent document list"), ResidualPackageReceipt: NewText("安装收据", "Package receipt"), ResidualLaunchAgent: NewText("登录启动项", "Launch agent"), ResidualLaunchDaemon: NewText("系统守护进程", "Launch daemon"), ResidualDotConfigDir: NewText("配置目录", "Dotfile config directory"), ResidualExtensionSource: NewText("系统扩展（需在系统设置中关闭）", "System extension (turn off in System Settings)"), ResidualOther: NewText("其他残留", "Other residual"),
}

func (s ResidualSource) Label() string               { return s.LabelLang(Chinese) }
func (s ResidualSource) LabelLang(l Language) string { return residualSourceText[s].Get(l) }
