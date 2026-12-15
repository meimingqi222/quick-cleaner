# Agent Note: 无 plist 的后台服务要先 bootout，数据库守卫才能放行

Status: implemented

## Problem

卸载 CleanMyMac 这类应用后，`~/Library/Caches`、`HTTPStorages` 里的
helper 数据目录（如 `com.macpaw.CleanMyMac5.HealthMonitor`）清理永远失败：
0 文件删除、两项全报失败，界面只显示「未能清理」。

根因链：helper 是通过 SMAppService/BTM 注册的，磁盘上没有
`~/Library/LaunchAgents/*.plist` 残留可删，残留扫描找不到代理文件；但
launchd 里 `services` 仍有该 label，KeepAlive 不断拉起守护进程写
`Cache.db-wal` / `httpstorages.sqlite-wal`。于是两道防线同时拒绝：

1. `SpotCheckInUse`（`lsof +D`）报 `FailInUse`；
2. 即使当时没开文件，`IsLiveDatabase` 的「一小时内有过写入即视为活库」
   也永远成立——守护进程一直在写。

只删数据、不卸载 launchd 任务，守卫永远是对的；而守卫永远对，就永远删不掉。

## Decision

2026-12-15 收紧（取代下文旧的子标签匹配与内嵌 helper 预选）：自动 bootout
只限已授权身份的精确 label。独立的显式系统服务移除仍须验证关联和实体身份。
主应用带有某 helper 不证明它独占该 helper，内嵌组件不再自动获得清理授权。

`CleanAppResiduals`（darwin）在占用探测之前先
`residualLaunchdBootouts`：解析 `launchctl print gui/<uid>` 的
`services` 段，把属于 owner（孤儿项的 `OwnerBundleID`；应用项经 variadic
`owners` 传入的 RegistrySubpath）的 label 做 `bootout`。匹配只在组件
边界上成立（`id` 或 `id.` 前缀），`com.vendor.app2` 不会误踢
`com.vendor.app22`。

`disabled services` 段只是持久化标记：`bootout` 对其永远失败，不能当作
可卸载任务；`parseLaunchdServices` 只看 `services` 段，`parseLaunchdRegistered`
的占用展示语义不变。

清理侧把成功 bootout 的 label 集合传入 `cleanMacResidualsWith`。
2026-11-09 收紧：项目必须为 Certain，带有独立确认的 OwnerBundleID，且成功
卸载的 label 与该 owner 精确一致，才能去掉新鲜度限制；子标签、父应用、兄弟应用
和仅名称推断的 Possible 项均不放宽。扫描器只把已知主/内嵌 Bundle ID 与目标名称
精确匹配的 Certain 项绑定给对应 owner；没有证据的项保持无 owner。
按应用扫描的整批项目共享任一 bootout 的旧规则已撤销，厂商前缀猜测不能证明写入者。

`isLiveDatabaseOccupied` 仍保留形状检查和实时占用探针；失败或未知不授权删除。
正向回归代表有真实身份佐证的 helper，不能用 Possible fixture 暗示名称推断也可授权。

## Alternatives considered

**把 BTM 注册作为新残留条目列出并删除。** `disabled services` 的持久化
条目无对应文件路径，BTM 数据库本身不支持按 label 定向删除；bootout
已阻止再次拉起，条目本身无害且随系统清理消失。

**对全部残留项直接放宽新鲜度。** 没有 bootout 证明时，新 mtime 仍是
「可能有进程在写」的有效证据；放宽必须由本次 bootout 成功来背书。

## Consequences

SMAppService 注册的 helper 残留第一次可真正清掉；首次清理即生效，
无需等待 WAL 变陈旧。`bootout` 失败（任务不在 services、跨域等）只
回到原有保守路径，不会误删。Windows 签名增加 variadic owners 但忽略之。

## Verification

- `internal/residuals/apps_residual_clean_test.go::TestMacResidualCleanupBootsOwnedLaunchdJobAndDropsFreshDatabase`
- `internal/residuals/apps_residual_clean_test.go::TestResidualLabelOwnedByComponentBoundary`
- `internal/residuals/macos_text_test.go::TestMacResidualCommandEvidence`

Proved: 撤掉 booted 放宽逻辑后，booted owner 的新鲜 WAL 目录按原守卫
拒绝，focused 测试报 `booted owner's fresh database must clean` 红；恢复
后同 focused 转绿。输出见 `docs/agent-notes-evidence/2026-11-02-btm-residual-red.log`
与 `docs/agent-notes-evidence/2026-11-02-btm-residual-green.log`。
真机验证：对 `com.macpaw.CleanMyMac5.HealthMonitor` 实跑
`launchctl bootout` + 该管线，两个真实目录（2.1 MB + 602 KB）均被移入
废纸篓，launchd 服务消失。


2026-11-09 收紧回归：

- `internal/residuals/apps_residual_clean_test.go::TestMacResidualBootoutKeepsSiblingDatabaseGuard`
- `internal/residuals/apps_residual_clean_test.go::TestMacResidualDatabaseRelaxationRequiresExactConfirmedWriter`
- `internal/residuals/apps_residual_scan_test.go::TestMacResidualScanExcludesEmbeddedHelpersEvenAfterTrash`

Proved: natural red — Selected.Agent 的 bootout 错误放宽了仅按厂商匹配的兄弟应用
Other 的数据库保护；见 `docs/agent-notes-evidence/2026-11-09-residual-review-red.log`。
修复后同 focused 转绿，见 `docs/agent-notes-evidence/2026-11-09-residual-review-green.log`。
补充验证 exact/possible/no-owner/updater/parent/failed 六种证据，确认正向 helper
仍能精确绑定实际 writer，不能通过全面禁用放宽来掩盖问题。


Proved: manufactured red — 只撤扫描器的逐项 owner 绑定，原生 helper 身份夹具在
helper data lost its exact writer identity 断言失败；立即恢复后同 focused 通过。
证据为 `docs/agent-notes-evidence/2026-11-09-residual-writer-identity-red.log` 与
`docs/agent-notes-evidence/2026-11-09-residual-writer-identity-green.log`。
