# Agent Note: 孤儿巡检只更新待核对列表，不再打断用户

Status: implemented

## Problem

后台孤儿残留巡检每 30 分钟刷新一次。旧实现每次都先删掉 `orphans` 行再重建，选中态被清空，并调用浮动提醒窗口；浮窗的「稍后 / 跳过」实际只调 `Dismiss()` 关闭窗口，没有记住任何状态，所以同一批候选关掉后下轮巡检必然再弹。截图里的批次只有 1.1 MB，其中若干项为 0 B，且包含 Java / Biome 这类没有 `.app` 登记的开发工具缓存，不值得打断式提醒。

## Decision

- **巡检结果与用户操作绑定稳定身份。** `orphanBatchFingerprint` 对候选的 owner+path 集合取排序后哈希，忽略顺序与字节数。同一批候选被重新扫描时，托盘行沿用上一次的选中态；托盘与 Apps 页的 snooze/ignore/restoration 都按这个指纹记账，不再按会重建的行 ID。
- **后台巡检不再主动弹窗。** `orphanSweep` 只刷新托盘与 Apps 复核列表；只有废纸篓 / 应用目录 diff 明确观测到删除的 `reportUninstalled` 才调用 `surfaceAlert()`。浮窗的跳过按钮文案改为「仅关闭本次」，不再暗示已记住抑制。
- **0 B 候选不计入可操作批次。** `splitOrphanCandidates` 把零字节目录折叠成计数，显示在托盘行的「空目录 N 项」；它们不进入待勾选列表，也不会单独触发提醒。空白目录本身可能仍需手工检查，所以只在列表里展示计数，不自动删除。
- **「稍后」与「不再提示」有真实语义。** 托盘里的孤儿候选卡提供「稍后 24 小时」「稍后 7 天」「不再提示」三个动作；进入 `core.Settings.OrphanSuppressed` 持久化。snooze 到期自动失效，ignore 持续到用户恢复。托盘的「已隐藏的候选批次」和 Apps 复核面板都列出被抑制批次并提供「恢复显示」。旧设置文件缺失该字段时按空 map 处理，CLI 严格加载器也不会因 `null` 拒绝。
- **只有孤儿候选有这些动作。** 观测到的卸载行没有稳定 owner+path 指纹，继续沿用原一次性提醒与复核流程，不套用 snooze/ignore。

## Alternatives considered

- 保留浮窗但每批只弹一次：仍需记住浮窗自身的展示状态，且与「后台巡检只是候选」的定位冲突。拒绝。
- 「稍后 / 跳过」继续只关窗口：正是重复提醒的根因。拒绝。
- 把 0 B 目录直接从界面抹掉：用户会失去「这批里有什么」的信息。改为折叠计数。
- 按 Bundle ID 做 ignore：不同批次会互相误伤；同一 owner 新增路径也识别不出。改用 owner+path 指纹。
- 把 snooze/ignore 只存内存：重启后重复提醒会回来。改用 `core.Settings` 持久化，并保证旧设置兼容。

## Consequences

- 后台巡检发现的候选现在只在托盘与 Apps 页出现；用户必须主动打开这两处查看。这是去掉打断式提醒的代价。
- 托盘里的孤儿候选卡增加三个小按钮，高度略增；滚动区与固定底栏保持不变。
- 被抑制的批次在托盘和 Apps 复核面板各有一处恢复入口；snooze 到期后无需手动恢复。
- 空目录计数只作为提示，不是可清理项；`Application Support` 等待核对项仍需用户手动勾选，默认不选中。

## Verification

- `internal/app/leftover_suppression_test.go::TestOrphanBatchFingerprintIsStableForSameOwnersAndPaths`
- `internal/app/leftover_suppression_test.go::TestSplitOrphanCandidatesFoldsEmptyItems`
- `internal/app/leftover_suppression_test.go::TestOrphanSuppressionSnoozeIgnoreAndRestore`
- `internal/app/leftover_suppression_test.go::TestOrphanSweepNeverSurfacesFloatingAlert`
- `internal/app/leftover_suppression_test.go::TestOrphanSweepKeepsSelectionForUnchangedBatch`
- `internal/app/leftover_suppression_test.go::TestOrphanSweepDropsSuppressedBatch`
- `internal/app/leftover_suppression_test.go::TestSuppressedSettingsJSONRoundTrip`
- `internal/ui/tray_popover_test.go::TestTrayPopoverSuppressionActions`

Proved: TDD red — before the suppression helpers/settings existed, the focused `internal/app` test file failed to build with `undefined: orphanBatchFingerprint`, `undefined: splitOrphanCandidates`, missing `Root.orphanBatchBlocked`, and missing `core.Settings.OrphanSuppressed`; after implementation the same focused tests passed. Log: `docs/agent-notes-evidence/2026-12-08-orphan-alert-suppression-red.log`.

Proved: manufactured red — adding `r.surfaceAlert()` back into `orphanSweep` made `TestOrphanSweepNeverSurfacesFloatingAlert` fail with `orphan sweep opened the floating alert 1 times`; after removing the temporary line the identical focused test passed. Logs: `docs/agent-notes-evidence/2026-12-08-orphan-alert-no-popup-red.log` and `docs/agent-notes-evidence/2026-12-08-orphan-alert-no-popup-green.log`.

Full local validation: `go vet ./...`, `go test ./... -count=1`, `go build ./...` passed on 2026-12-08; no cleanup was executed.
