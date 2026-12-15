# Agent Note: Windows 残留扫描与清理不得整项删除共享环境变量、系统注册表根键与共享容器目录

Status: implemented

## Problem

在追查 Windows 残留清理误伤系统服务后，对全链路安全审计发现同类高危缺口，其中第一项已在实机发生：

1. **共享用户环境变量整条清空（实机已发生）**：卸载 `Ollama` 等写入 `HKCU\Environment\Path` 的应用时，`scanWindowsResidualRegistry` 的 `user_environment_keys` 分支因 `c.mentions(text)` 命中整个 `Path` 值而标成 `Certain`（默认勾选）；清理层 `DeleteValue("Path")` 把用户全部 `PATH` 条目连根清零。同类还有 `PATHEXT`、`TEMP`、`TMP`、`PSModulePath`、`PYTHONPATH`、以及任意分号分隔的多程序路径变量。
2. **`SOFTWARE` 一级配置键缺少系统/共享命名空间过滤**：`windowsResidualBlockedVendorNamespace` 仅保护了 `ResidualVendorRegKey`，未覆盖 `ResidualConfigRegKey` / `ResidualLikelyConfigRegKey`；卸载名称含 `Classes`、`Policies`、`Clients`、`OpenSSH`、`ODBC` 等词的应用会直接命中 `HKLM\SOFTWARE\Classes`、`HKCU\Software\Classes`、`HKLM\SOFTWARE\Policies` 等系统根键，且平台层 `DeleteRegistry` 无系统根键硬拒绝。
3. **共享容器根目录与卸载器父目录误删**：`internal/cleaner/safety.go` 缺少 `%LOCALAPPDATA%\Programs`、`%LOCALAPPDATA%\Packages`、`Program Files\Common Files`、`Program Files\WindowsApps`、`Program Files\Windows Defender` / `WindowsPowerShell` 等系统内置程序目录、`Windows\Installer`、`Windows\SystemApps`、`ProgramData\Microsoft` / `Package Cache` 与用户 `Start Menu\Programs` 根目录保护；同时 `ResidualUninstallerLeftover` 未验证卸载器父目录归属且绕过 `suiteFamilyInstalled`，可直接以 `Certain` 整目录删除共享父目录。
4. **通用可执行文件名与系统项弱归属**：`App Paths` 在默认值明确指向其他目录时仍因 `c.exes` 同名被标 `Certain`；`generic_executable_names` 未覆盖 `python.exe`、`node.exe`、`msedge.exe`、`powershell.exe` 等常见捆绑运行时；`Run` 键未过滤系统二进制；计划任务 `windowsResidualSystemFile` 未识别未展开的 `%SystemRoot%\` 且 `DeleteTask` 无 `\Microsoft\Windows\` 守卫；`RegisteredApplications` 未排除指向 `SOFTWARE\Microsoft\` / `SOFTWARE\Windows\` 的系统内置项。

## Decision

1. **共享环境变量双层保护**：在 `internal/platform/apps_residual_clean_windows_policy.go` 新增 `IsProtectedWindowsUserEnvVar` 与 `IsProtectedWindowsRegistryValue`，在扫描层（`apps_residual_windows_registry.go`）与删除层（`apps_residual_clean_windows.go`）共同禁止整条删除 `Path`、`PATHEXT`、`TEMP`、`TMP`、`PSModulePath`、`COMSPEC`、`OneDrive*`、`PYTHONPATH`、`NODE_PATH`、`CLASSPATH`、`INCLUDE`、`LIB` 等系统/共享环境变量；扫描层检查展开后的分号列表，每一段均须归一化后位于应用安装目录。执行层在删除前读取当前字符串并与扫描时保存的摘要比对，缺少摘要、读取失败或内容不符时均拒绝删除。
2. **系统注册表根键双层保护**：`ResidualConfigRegKey` / `ResidualLikelyConfigRegKey` 统一经过 `windowsResidualBlockedVendorNamespace` 过滤；平台层新增 `IsProtectedWindowsRegistryKey`，在 `DeleteRegistry` 执行前硬拒绝整键删除系统根键与公共锚点键本身（放行单条值删除及锚点下的应用子键）。
3. **中央安全目录补齐与卸载器残骸收紧**：在 `internal/cleaner/safety.go` 补齐 Windows 共享容器根目录（仅保护目录自身，不阻断其下合法应用子项）及 Windows 内置 `Program Files` 系统组件目录子树（含 `WindowsApps`、`Windows Defender`、`WindowsPowerShell` 等）与 `Windows\Installer` 目录本身、`Windows\SystemApps` 子树；`apps_residual_windows_files.go` 的 `ResidualUninstallerLeftover` 只有父目录位于应用安装目录内时才按目录列出，套件家族仍在时降为「可能」。外部父目录只以「可能」列出卸载器文件本身。文件清理只授权终止镜像路径等于选中文件的进程。
4. **`App Paths`、`Run`、通用 EXE、计划任务与 `RegisteredApplications` 收紧**：
   - `App Paths` 仅在默认值命中 `c.install` 或默认值为空且命中 `c.exes` 时认领，绝不覆盖明确指向其他目录的登记；
   - `Run` 跳过 `platform.IsProtectedWindowsServiceImage` 命中的系统二进制，以展开后的可执行文件路径作为确定归属证据；
   - `rules/residual-windows.toml` 升级至 version 7，将常见捆绑运行时与系统工具名补入 `generic_executable_names`；
   - `windowsResidualSystemFile` 覆盖 `%systemroot%\`、`%windir%\`、`\systemroot\`、`\windows\servicing\`；平台层 `DeleteTask` 接入 `IsProtectedWindowsTask` 硬拒绝 `\Microsoft\Windows\`；
   - `RegisteredApplications` 跳过指向 `SOFTWARE\Microsoft\` / `SOFTWARE\Windows\` 的系统内置项（非微软自身产品）。

## Alternatives considered

- **仅在扫描层拦截，不加平台层删除守卫**：如果未来新增扫描入口或复核逻辑绕过旧过滤条件，`DeleteRegistry` / `DeleteTask` 仍会直接破坏 `HKCU\Environment\Path` 或 `SOFTWARE\Classes`；双层守卫把安全不变量锁死在执行边界。
- **在 `safety.go` 中将 `Windows\Installer` 整棵子树或 `AppData\Local\Temp` 标成 `IsProtected`**：违背 P35 与 P137（`Windows\Installer` 子树已由 `IsSystemManagedLocation` 管理，`AppData\Local\Temp` 是 `user_temp` 规则目标）；因此仅保护共享容器目录本身（exact），保留其下具体应用子项的合法清理能力。
- **为 `HKCU\Environment\Path` 实现就地编辑剔除单段路径**：修改 `Path` 字符串涉及 `REG_EXPAND_SZ` 类型保持、环境变量广播与潜在并发覆写风险，当前先严格禁止整条删值，彻底止血。

## Consequences

- `HKCU\Environment\Path`、多段共享环境变量、系统注册表根键、系统计划任务及 Windows 共享容器根目录在扫描和删除两层均无法被误删。
- 具体应用专属环境变量（如 `OLLAMA_HOME` 或全部段均属该应用的变量）、专属配置子键、应用安装目录内的卸载器目录和指向本应用的 `App Paths` 仍正常检出并清理。

## Verification

- `internal/cleaner/safety_test.go::TestWindowsSafetyPolicy`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualProtectsSharedEnvSystemRegAppPathsAndRegisteredApps`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualUninstallerLeftoverAndSystemTasksGuards`
- `internal/platform/apps_residual_clean_windows_policy_test.go::TestWindowsResidualCleanProtectsSystemRegistryEnvAndTasks`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualRejectsForeignEnvSegmentsAndRunArguments`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualUninstallerRequiresDirectoryOwnership`
- `internal/residuals/apps_residual_clean_windows_policy_test.go::TestWindowsResidualCleanFilesystemSafetyIdentityAndRecycle`
- `internal/platform/apps_residual_clean_windows_test.go::TestWindowsResidualCleanRechecksEnvironmentValue`

Proved: natural red (TDD) — running `go test -v ./internal/core -run "TestWindowsSafetyPolicy|TestWindowsResidualProtectsSharedEnvSystemRegAppPathsAndRegisteredApps|TestWindowsResidualUninstallerLeftoverAndSystemTasksGuards"` before the fix failed all three tests (`claimed user env vars = [OLLAMA_HOME OLLAMA_MULTI Path SHARED_TOOLS], want [OLLAMA_HOME OLLAMA_MULTI]`, `shared uninstaller parent directory claimed wholesale`, and 15 missing protected paths in `TestWindowsSafetyPolicy`), logged in `docs/agent-notes-evidence/2026-12-02-windows-residual-shared-infrastructure-red.log`. After applying the dual-layer scan, safety, rule, and clean guards, all focused core and platform tests passed cleanly, logged in `docs/agent-notes-evidence/2026-12-02-windows-residual-shared-infrastructure-green.log`.

Proved: 复审先红，外部路径段、Run 参数、GUID 或同名父目录和同目录进程均触发误判，见 `docs/agent-notes-evidence/2026-12-02-windows-residual-shared-review-red.log`。仅在临时覆盖文件中关闭环境变量摘要比对，值添加外部路径后仍被删除，见 `docs/agent-notes-evidence/2026-12-02-windows-residual-env-recheck-red.log`。修复后专项均通过，见 `docs/agent-notes-evidence/2026-12-02-windows-residual-shared-review-green.log`。
