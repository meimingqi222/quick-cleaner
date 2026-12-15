# Agent Note: Windows 厂商配置项反查不能整键认领共享注册表键

Status: implemented

## Problem

在 Windows 卸载「腾讯移动应用引擎」（安装目录 `D:\Program Files\Tencent\Androws\Application`）后的残留扫描中，`HKCU\Software\AMD\HKIDs` 被标成「确定 · 厂商配置项」并默认勾选待整键删除。实机核查发现 `HKCU\Software\AMD\HKIDs` 是 AMD 显卡驱动记录本机各 GPU/DX 进程的共享表（含 22 条记录，涵盖 `ShellHost.exe`、`NVIDIA Overlay.exe`、`Notion.exe` 等系统与第三方软件），仅因其中 1 条值提到 `CefRendererProcess.exe` 路径就触发了整键认领。

根因在 `internal/residuals/apps_residual_windows_registry.go` 与 `internal/residuals/apps_residual_windows_policy.go`：
1. `scanWindowsResidualRegistry` 遍历 `SOFTWARE` 下两级子键时，只要键内任意一条值文本包含安装路径就整键标为 `ResidualVendorRegKey`（`Certain`），既不跳过系统/跨应用驱动命名空间，也不检查键内是否还记录了其他外部程序。
2. 当一级厂商父键（如 `Software\Tencent`）自身有值提到安装路径时，会直接整键认领父键并跳过子键，存在连带删掉同厂商其他软件配置的风险。
3. `windowsResidualContext.mentions` 使用裸 `strings.Contains`，缺少路径起止边界判断，可能把 `C:\Program Files\Foo` 误匹配到兄弟目录 `C:\Program Files\Foo2` 或 `C:\Program Files\Foo_old`。

## Decision

1. **路径边界收敛**：`windowsResidualContext.mentions` 改为 `windowsPathMentions`，要求安装路径在归一化文本中的起止位置均落在路径边界（前不为 ASCII 标识符字符，后为结尾、`\` 或路径/命令定界符），循环扫描全部出现位置以避免前置兄弟前缀遮挡后续真实命中。
2. **命名空间隔离**：`scanWindowsResidualRegistry` 在值文本反查 `ResidualVendorRegKey` 时始终跳过系统基础设施根（`WOW6432Node`、`Microsoft`、`Windows`、`Classes`、`Policies`、`Clients`、`RegisteredApplications`、`ODBC`、`OpenSSH`、`Default`）；对跨应用硬件/平台共享根（`AMD`、`ATI`、`NVIDIA Corporation`、`Intel`、`Realtek`、`Qualcomm`、`Valve`、`Google`、`Apple Computer, Inc.`、`Mozilla`、`MozillaPlugins`），仅当当前应用自身的发布者、名称或安装路径段拥有该命名空间时才允许下钻。
3. **多程序共享键拒绝（内容不变量）**：`windowsRegistryKeyHasForeignProgram` 提取键内所有 Windows 绝对路径，若存在落在 `c.install` 之外的可执行/模块文件、系统/安装目录路径，或指向两个及以上不同外部根的路径，即判定为多程序共享键并禁止整键认领——即使正在卸载该厂商自身软件（如卸载 AMD 工具时的 `HKCU\Software\AMD\HKIDs`）也不例外。
4. **一级厂商父键保护**：`SOFTWARE` 下的一级键只要有子键，就不整键认领，只检查并认领命中的二级子键；只有成功枚举并确认没有子键的一级键才按上面的内容不变量整键认领。`internal/platform/apps_residual_windows.go` 保留枚举错误，不能把读取失败当作空键。专属的 `SOFTWARE\<token>` 已由直接 `ResidualConfigRegKey` 匹配覆盖。
5. **路径结束边界不含空格**：`windowsPathEndBoundary` 不把空格、Tab 当边界，`Foo Insiders`、`Foo (old)` 这类空格续名的兄弟安装目录不再算命中。

2026-11-28 复审修订：最初的第 4 条用 `windowsResidualVendorParentShared` 判断父键是否共享，只在发布者名与键名归一化后完全相等时才认定多产品父键，并且只读直接子键的值。真实腾讯发布者「Tencent Technology(Shenzhen) Company Limited」对不上；兄弟子键（如 `QQ`）常常不记路径，或把外部程序记在更深一层；子键读不出时又按「不共享」处理。这三条任一成立，`Software\Tencent` 都会整键「确定」，连带删掉 QQ 子树。按共享与否逐项判断总有读不到的地方，所以改成结构规则：有子键就不整键认领。代价是专属 `Software\<App>` 若有子键且键名不等于应用 token，只能认领到命中的子键。第 5 条同样来自复审：VS Code 的安装目录会把 `Microsoft VS Code Insiders` 当成自己的路径。

## Alternatives considered

- **只加 `AMD` / `HKIDs` 硬编码黑名单**：挡不住任何未列举的第三方工具、监控软件或游戏启动器下的共享进程表（如 `SomeThirdPartyTool\GameTracker`）。内容不变量检测能泛化拦截未知共享键，同时保留系统与常见硬件根的命名空间防线作为单条记录场景的兜底。
- **把所有 `ResidualVendorRegKey` 降级为 `Possible` 或彻底删除反查通道**：会丢失中文软件/英文键名映射（例如应用名与注册表子键名不一致、仅在值里记录 `InstallDir` 的专属配置键）的正常清理能力；`TestWindowsResidualRegistryRoutesAndViews` 仍验证专属厂商键按 `Certain` 检出。
- **把外部所有非 `c.install` 路径一律视为共享键**：真实专属配置键常同时记录 `InstallDir` 和 `DataDir = C:\Users\...\AppData\Roaming\App`，一刀切会导致大量漏检；限定为外部程序/系统路径或多外部根即可精准区分专属配置键与多程序共享表。

## Consequences

- `HKCU\Software\AMD\HKIDs`、`HKCU\Software\Microsoft\*`、第三方共享追踪键以及多产品厂商父键不会再被误判为「确定」残留整键删除。
- 真实独占的 `SOFTWARE\<Vendor>\<App>` 或无共享子键的专属 `SOFTWARE\<Vendor>`（即使额外带有一条用户数据目录路径）仍正常检出。
- 若未来某个第三方工具把单条历史记录写在未列举的非系统命名空间且键内暂无第二条外部路径，仍可能命中；可通过在残留扫描日志中观察并持续收紧共享键判据。

## Verification

- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualNamePolicy`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualRegistryRoutesAndViews`

Proved: natural red (TDD) — running `go test -v ./internal/core -run "TestWindowsResidualNamePolicy|TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys"` before the fix failed both `TestWindowsResidualNamePolicy` (`mentions matched non-boundary path "C:\\Program Files\\Foo2\\app.exe"` etc.) and `TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys` (`vendor registry keys = [HKCU\Software\AMD\HKIDs HKCU\Software\AMD\SingleHit HKCU\Software\Microsoft\SomeHistory HKCU\Software\SomeThirdPartyTool\GameTracker HKCU\Software\Tencent], want [HKCU\Software\Tencent\Androws]`), logged in `docs/agent-notes-evidence/2026-11-28-windows-shared-vendor-regkey-red.log`. After applying the fix, the identical focused test command passed cleanly, logged in `docs/agent-notes-evidence/2026-11-28-windows-shared-vendor-regkey-green.log`.

复审修订（TDD 先红）：在 `TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys` 里加入真实发布者名、不记路径的 QQ 兄弟子键、外部 QQ.exe 记在它的 Deep 孙子键的场景，在 `TestWindowsResidualNamePolicy` 的兄弟路径表里加入 Foo Insiders 与 Foo (old) 两个空格续名目录。修复前同一条 focused 命令失败为 `real-publisher vendor registry keys = [HKCU\Software\Tencent], want [HKCU\Software\Tencent\Androws]` 和两条 `mentions matched non-boundary path`，见 `docs/agent-notes-evidence/2026-11-28-windows-vendor-parent-and-space-boundary-red.log`；修复后转绿，见 `docs/agent-notes-evidence/2026-11-28-windows-vendor-parent-and-space-boundary-green.log`。

Proved: 同一厂商键测试增加子键枚举拒绝访问、但键的值仍可读的反例。修复前断言失败：`claimed vendor key after subkey enumeration failed`；保留枚举错误后通过。见 `docs/agent-notes-evidence/2026-11-28-windows-vendor-enumeration-red.log` 与 `docs/agent-notes-evidence/2026-11-28-windows-vendor-enumeration-green.log`。
