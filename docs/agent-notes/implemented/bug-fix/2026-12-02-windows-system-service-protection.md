# Agent Note: Windows 残留扫描与清理不得认领或删除系统服务与驱动

Status: implemented

## Problem

在 Windows 上卸载第三方许可证管理器后的残留扫描中，Windows 内置核心系统服务 `HKLM\SYSTEM\CurrentControlSet\Services\LicenseManager` 被标为 `[疑似服务]`（`ResidualLikelyService`）。清理时 `RegDeleteTreeW` 递归删除该服务键：主键与 `State`/`TriggerInfo` 因系统 ACL 拒绝访问得以保留，但权限较松的 `Parameters` 子键（内含 `ServiceDll = %SystemRoot%\System32\LicenseManagerSvc.dll`）被直接删掉。此后 `svchost.exe -k LocalService -p` 每次启动 `LicenseManager` 均报 Event 7023（系统找不到指定的文件），导致 DCOM 激活超时，Microsoft Store 应用安装与更新在 `AcquiringLicense` 阶段失败并报 `0x80080005`（`CO_E_SERVER_EXEC_FAILURE`）。

根因有两层：
1. `internal/residuals/apps_residual_windows_registry.go` 扫描 `service_keys` 时，对 `ResidualLikelyService` 仅检查 `image != "" && c.matches(name)`（`LicenseManager` 的归一化名 `licensemanager` 满足 `acmelicensemanager` 的反向半长子串匹配），既未展开 `ImagePath`，也未排除 Windows 系统目录、`svchost.exe` 托管服务、`System32\drivers\` 内核驱动或系统 `Parameters\ServiceDll`。
2. `internal/platform/apps_residual_clean_windows.go` 的 `DeleteRegistry` 与 `StopService` 在触碰 `HKLM\SYSTEM\CurrentControlSet\Services\<name>` 前缺少系统服务安全闸门；非原子的 `RegDeleteTreeW` 即使对父键返回 `ERROR_ACCESS_DENIED`，仍会先把可写子键删残。

## Decision

1. **统一系统服务镜像判定（`internal/platform/apps_residual_clean_windows_policy.go`）**：新增跨平台纯函数 `IsProtectedWindowsServiceImage(raw, expanded string) bool`，从命令行精确提取可执行镜像路径（兼容带引号、无引号带空格、`Expand` 剥去前引号留尾引号以及 `\??\`/`\\?\` NT 前缀，不把后续参数里的系统路径误判为镜像本身），同时检查未展开与展开后形态，拒绝以下系统服务：
   - `%SystemRoot%\`、`%windir%\`、`\SystemRoot\`、`System32\`、`SysWOW64\` 前缀；
   - 当前 `SystemRoot` 或任意 `<drive>:\Windows\` 目录下的可执行体与驱动（含 `DriverStore`、`servicing`、`Microsoft.NET`、`WinSxS`）；
   - 裸系统宿主名（`svchost.exe`、`lsass.exe`、`services.exe`、`dllhost.exe`、`trustedinstaller.exe` 等）。
2. **扫描层拦截（`internal/residuals/apps_residual_windows_registry.go`）**：`service_keys` 分支展开 `ImagePath`，对 `ImagePath` 或 `Parameters\ServiceDll` 命中 `platform.IsProtectedWindowsServiceImage` 的服务一律跳过，既不标 `ResidualService` 也不标 `ResidualLikelyService`；同时保留对第三方目录（含 `Program Files\WindowsApps\`）与展开后路径的正常匹配。
3. **清理层纵深守卫（`internal/platform/apps_residual_clean_windows.go`）**：在 `DeleteRegistry`（针对 `HKLM`/`HKLM32` 下 `SYSTEM\{CurrentControlSet,ControlSet*}\Services\<name>` 及其子键的键级删除，放行单条值删除如 `FirewallRules`）和 `StopService` 中，先只读核查该服务的 `ImagePath` 与 `Parameters\ServiceDll`；若命中受保护系统服务或无法读取确认安全（fail closed），直接拒绝，绝不调用 `RegDeleteTreeW` 或 `ControlService(STOP)`。

复审修订：服务只有在展开后的可执行文件位于应用安装目录内时，才以路径证据标为「确定」。参数可能是其他应用的数据目录。系统镜像判定先折叠盘符绝对路径的 `.` 和 `..`，否则等价路径会得到不同结论。清理层用 `GetStringValue` 读取两个注册表值，仅对明确的不存在结果按缺失处理，其他读取或展开错误交给守卫拒绝。

## Alternatives considered

- **仅在 `apps_residual_windows_registry.go` 用现有 `windowsResidualSystemFile` 过滤**：`windowsResidualSystemFile` 只查 `\windows\system32\` / `\windows\syswow64\` / `\windows\winsxs\`，既挡不住未展开的 `%SystemRoot%\...`、`\SystemRoot\...`、相对路径 `System32\drivers\...`、`C:\Windows\servicing\...`、`C:\Windows\Microsoft.NET\...`、裸 `svchost.exe`，也会被命令行参数中的系统路径误伤第三方服务，且无法在删除层防止 `RegDeleteTreeW` 半删。
- **维护内置 Windows 服务名黑名单**：Windows 版本迭代不断新增内置服务与 per-user 服务模板，黑名单永远不全；按 `ImagePath` / `ServiceDll` 所属位置与系统宿主特征拦截对所有现存与未来系统服务及驱动生效。
- **彻底取消 `ResidualLikelyService` 模糊匹配**：会破坏既有第三方服务（非安装目录路径但同名服务）的清理能力和 `TestWindowsResidualRegistryRoutesAndViews` 契约；按系统镜像守卫拦截即可在不损失合法第三方清理的前提下彻底保护系统服务。

## Consequences

- 任何指向 Windows 系统目录、`svchost.exe`、系统驱动或系统 `ServiceDll` 的服务都不会再出现在残留列表中，即使直接传入 `DeleteRegistry` 或 `StopService` 也会在触碰 SCM 或 `RegDeleteTreeW` 前被 fail-closed 拦截。
- 第三方服务（包括安装在 `Program Files`、`Program Files (x86)`、`Program Files\WindowsApps` 或命令行参数提及 `System32` 的服务）以及 `FirewallRules` 单条值删除均不受影响。
- 若极少数第三方组件把服务注册在 `C:\Windows\...` 下，将按系统服务策略拒绝自动删除，避免误伤系统或硬件驱动基础设施。

## Verification

- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualServiceRejectsSystemServices`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualServiceOwnershipUsesExecutablePath`
- `internal/platform/apps_residual_clean_windows_policy_test.go::TestWindowsResidualCleanProtectsSystemServices`
- `internal/platform/apps_residual_clean_windows_test.go::TestWindowsResidualCleanInspectsHostSystemServiceReadOnly`
- `internal/platform/apps_residual_clean_windows_test.go::TestWindowsResidualCleanServiceValueReadErrors`

Proved: natural red (TDD) — running `go test -v ./internal/core -run TestWindowsResidualServiceRejectsSystemServices` before the fix failed all 9 system service variants (`svchost-unexpanded`, `svchost-expanded`, `systemroot-driver`, `relative-driver`, `nt-path-driver`, `dotnet-host`, `servicing-exe`, `bare-svchost`, `system-service-dll`), each asserting `claimed protected Windows system service LicenseManager (...)`, logged in `docs/agent-notes-evidence/2026-12-02-windows-system-service-protection-red.log`. After implementing the shared `IsProtectedWindowsServiceImage` guard in both scan and clean paths, both focused core and platform test suites passed cleanly, logged in `docs/agent-notes-evidence/2026-12-02-windows-system-service-protection-green.log`.

Proved: 复审先红，两个仅在参数里引用安装目录的第三方服务被标为「确定」，带 `..` 的系统镜像漏判、目录外的第三方镜像误判，无查询权限的只读注册表句柄读值返回 `nil` 而非 `ERROR_ACCESS_DENIED`。证据见 `docs/agent-notes-evidence/2026-12-02-windows-system-service-review-red.log`。修复后三个测试通过，见 `docs/agent-notes-evidence/2026-12-02-windows-system-service-review-green.log`。
