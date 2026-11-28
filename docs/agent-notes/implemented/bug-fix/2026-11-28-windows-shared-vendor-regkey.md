# Agent Note: Windows 厂商配置项反查不能整键认领共享注册表键

Status: implemented

## Problem

在 Windows 卸载「腾讯移动应用引擎」（安装目录 `D:\Program Files\Tencent\Androws\Application`）后的残留扫描中，`HKCU\Software\AMD\HKIDs` 被标成「确定 · 厂商配置项」并默认勾选待整键删除。实机核查发现 `HKCU\Software\AMD\HKIDs` 是 AMD 显卡驱动记录本机各 GPU/DX 进程的共享表（含 22 条记录，涵盖 `ShellHost.exe`、`NVIDIA Overlay.exe`、`Notion.exe` 等系统与第三方软件），仅因其中 1 条值提到 `CefRendererProcess.exe` 路径就触发了整键认领。

根因在 `internal/core/apps_residual_windows_registry.go` 与 `internal/core/apps_residual_windows_policy.go`：
1. `scanWindowsResidualRegistry` 遍历 `SOFTWARE` 下两级子键时，只要键内任意一条值文本包含安装路径就整键标为 `ResidualVendorRegKey`（`Certain`），既不跳过系统/跨应用驱动命名空间，也不检查键内是否还记录了其他外部程序。
2. 当一级厂商父键（如 `Software\Tencent`）自身有值提到安装路径时，会直接整键认领父键并跳过子键，存在连带删掉同厂商其他软件配置的风险。
3. `windowsResidualContext.mentions` 使用裸 `strings.Contains`，缺少路径起止边界判断，可能把 `C:\Program Files\Foo` 误匹配到兄弟目录 `C:\Program Files\Foo2` 或 `C:\Program Files\Foo_old`。

## Decision

1. **路径边界收敛**：`windowsResidualContext.mentions` 改为 `windowsPathMentions`，要求安装路径在归一化文本中的起止位置均落在路径边界（前不为 ASCII 标识符字符，后为结尾、`\` 或路径/命令定界符），循环扫描全部出现位置以避免前置兄弟前缀遮挡后续真实命中。
2. **命名空间隔离**：`scanWindowsResidualRegistry` 在值文本反查 `ResidualVendorRegKey` 时始终跳过系统基础设施根（`WOW6432Node`、`Microsoft`、`Windows`、`Classes`、`Policies`、`Clients`、`RegisteredApplications`、`ODBC`、`OpenSSH`、`Default`）；对跨应用硬件/平台共享根（`AMD`、`ATI`、`NVIDIA Corporation`、`Intel`、`Realtek`、`Qualcomm`、`Valve`、`Google`、`Apple Computer, Inc.`、`Mozilla`、`MozillaPlugins`），仅当当前应用自身的发布者、名称或安装路径段拥有该命名空间时才允许下钻。
3. **多程序共享键拒绝（内容不变量）**：`windowsRegistryKeyHasForeignProgram` 提取键内所有 Windows 绝对路径，若存在落在 `c.install` 之外的可执行/模块文件、系统/安装目录路径，或指向两个及以上不同外部根的路径，即判定为多程序共享键并禁止整键认领——即使正在卸载该厂商自身软件（如卸载 AMD 工具时的 `HKCU\Software\AMD\HKIDs`）也不例外。
4. **一级厂商父键保护**：`windowsResidualVendorParentShared` 在一级键存在子键且键名仅匹配发布者（不匹配应用名），或任一直接子键包含外部程序路径时，禁止整键认领一级父键，转为只检查其二级子键。

## Alternatives considered

- **只加 `AMD` / `HKIDs` 硬编码黑名单**：挡不住任何未列举的第三方工具、监控软件或游戏启动器下的共享进程表（如 `SomeThirdPartyTool\GameTracker`）。内容不变量检测能泛化拦截未知共享键，同时保留系统与常见硬件根的命名空间防线作为单条记录场景的兜底。
- **把所有 `ResidualVendorRegKey` 降级为 `Possible` 或彻底删除反查通道**：会丢失中文软件/英文键名映射（例如应用名与注册表子键名不一致、仅在值里记录 `InstallDir` 的专属配置键）的正常清理能力；`TestWindowsResidualRegistryRoutesAndViews` 仍验证专属厂商键按 `Certain` 检出。
- **把外部所有非 `c.install` 路径一律视为共享键**：真实专属配置键常同时记录 `InstallDir` 和 `DataDir = C:\Users\...\AppData\Roaming\App`，一刀切会导致大量漏检；限定为外部程序/系统路径或多外部根即可精准区分专属配置键与多程序共享表。

## Consequences

- `HKCU\Software\AMD\HKIDs`、`HKCU\Software\Microsoft\*`、第三方共享追踪键以及多产品厂商父键不会再被误判为「确定」残留整键删除。
- 真实独占的 `SOFTWARE\<Vendor>\<App>` 或无共享子键的专属 `SOFTWARE\<Vendor>`（即使额外带有一条用户数据目录路径）仍正常检出。
- 若未来某个第三方工具把单条历史记录写在未列举的非系统命名空间且键内暂无第二条外部路径，仍可能命中；可通过在残留扫描日志中观察并持续收紧共享键判据。

## Verification

- `internal/core/apps_residual_windows_policy_test.go::TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys`
- `internal/core/apps_residual_windows_policy_test.go::TestWindowsResidualNamePolicy`
- `internal/core/apps_residual_windows_policy_test.go::TestWindowsResidualRegistryRoutesAndViews`

Proved: natural red (TDD) — running `go test -v ./internal/core -run "TestWindowsResidualNamePolicy|TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys"` before the fix failed both `TestWindowsResidualNamePolicy` (`mentions matched non-boundary path "C:\\Program Files\\Foo2\\app.exe"` etc.) and `TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys` (`vendor registry keys = [HKCU\Software\AMD\HKIDs HKCU\Software\AMD\SingleHit HKCU\Software\Microsoft\SomeHistory HKCU\Software\SomeThirdPartyTool\GameTracker HKCU\Software\Tencent], want [HKCU\Software\Tencent\Androws]`), logged in `docs/agent-notes-evidence/2026-11-28-windows-shared-vendor-regkey-red.log`. After applying the fix, the identical focused test command passed cleanly, logged in `docs/agent-notes-evidence/2026-11-28-windows-shared-vendor-regkey-green.log`.
