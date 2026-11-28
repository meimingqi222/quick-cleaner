# Agent Note: Windows 诊断证据不进默认智能清理

Status: implemented

## Problem

Windows 智能清理的默认勾选项把两类诊断证据当成普通可重建缓存：

- `C:\Windows\Logs` 被 `recommended = true` 默认选中并永久删除。实测目录里除 `.log` 外还有 `.etl`、`.xml`、`.cab`，是 Windows Update、CBS、DISM 排查故障时可能只有一份的现场证据。
- `%LOCALAPPDATA%\CrashDumps` 也被默认选中。崩溃转储正是默认勾选规范里明确排除的唯一诊断副本。
- `D3DSCache` 是可重建着色器缓存，却归在「日志与崩溃转储」类别；界面副标题又说默认只勾可重建缓存，用户无法从分类和文案判断真实风险。

## Decision

- `rules/windows.toml`：`Windows\Logs` 与 `CrashDumps` 仍扫描、仍展示、仍可手动勾选，但 `recommended = false`。
- `rules/engine.toml`：`Logs` 类别调成 `caution`，让类别颜色与“可能有诊断价值”的语义一致。类别策略只表达风险；是否默认勾选仍以每个 target 的 `Recommended` 为准。
- `rules/windows.toml`：`D3DSCache` 改归 `UserCache`，继续默认勾选；它是可重建缓存，不是日志。
- `internal/ui/junk_i18n.go`：副标题明确系统日志、崩溃转储、临时数据与开发产物需要手动确认。

## Alternatives considered

- **直接隐藏这些目标。** 拒绝：展示不是成本，用户仍应能查看并手动选择。
- **只把 Logs 类别改成 caution。** 拒绝：类别策略不控制逐 target 的 `Recommended`，默认勾选不会变。
- **给日志加年龄门后仍默认勾选。** 拒绝：旧日志和崩溃转储往往是排查历史故障的唯一证据，年龄不能证明可重建。
- **把 macOS 的普通 `.log` 扫描一并降级。** 本轮不改；macOS 规则已经排除 DiagnosticReports/CrashReporter/OneDrive/Apple 前缀，Windows 的问题是整棵系统诊断目录和 CrashDumps 被预选。

## Consequences

- Windows 默认智能清理不再永久删除 `Windows\Logs` 与 `CrashDumps`；它们仍出现在结果里，用户明确勾选后才会清理。
- 默认释放量可能变小，但推荐项与“可重建/可重新下载”的产品承诺一致。
- `D3DSCache` 在应用缓存类别下仍默认清理。

## Verification

- `internal/core/scan_providers_test.go::TestWindowsDiagnosticTargetsAreManualAndShaderCacheIsUserCache`
- `internal/ui/junk_test.go::TestJunkPageExclusionsFailuresAndLocalization`

Proved: 制造型红跑分别只撤回一处防护：两个 Windows 诊断目标恢复 `recommended = true` 时核心测试报 `Recommended:true`；`D3DSCache` 回到 `Logs` 时报分类错误；`Logs` 策略恢复 `safe` 时报 `logs policy = "safe", want caution`；副标题恢复旧文案时 UI 测试报 `selection policy subtitle missing`。证据见 `docs/agent-notes-evidence/2026-11-28-smart-clean-defaults-red.log`；恢复后同一组 focused 测试全绿，见 `docs/agent-notes-evidence/2026-11-28-smart-clean-defaults-green.log`。

Pitfalls checked: 未改清理执行、占用判断、身份复核或白名单；P15/P66/P120 的 fail-closed 与按文件独占删除保持不变。新增 P138 防止把诊断证据重新默认预选。
