# Agent Note: 残留归属证据等级、跨进程实例/索引锁与执行器一致边界

Status: implemented

## Problem

此前残留归属仅用二值 `Confidence`（`Possible`/`Certain`）与可空 `OwnerBundleID` 表达，导致三类隐式缺陷反复出现：

1. 显示名匹配（`Foo-Bar`）、`macConfigSlug` 归一化匹配（`FooBar`）与精确 Bundle ID 匹配全部标记为 `Certain`，下游按 `Confidence == Certain` 差异化处置（永久删除、放松 SQLite 新鲜度）时极易误删。
2. Windows 残留计划构造标明 `Disposal`，但执行器 `CleanAppResiduals` 硬编码 `MoveToTrash` 忽略参数，计划与实际行为静默分裂。
3. 非 Windows 上 MyGo 单实例锁按 bundle 身份隔离，签署后的 `.app` 与 `go run` 会同时启动并共享数据目录与磁盘索引，互相将水位写脏成 `ErrDiskIndexStale` 触发整盘全扫；同时 `log.go` 每行同步 `fsync` 在事件高峰放慢磁盘。

## Decision

- **引入强类型 `OwnershipEvidence` 枚举（[apps_residuals.go](internal/residuals/apps_residuals.go)）**：
  - 区分 `EvidenceOrphanHeuristic`、`EvidenceVendorFamily`、`EvidenceNameSlug`、`EvidenceDisplayName`、`EvidenceDeclaredRule`、`EvidenceAssociatedService`、`EvidenceExactBundleID`。
  - `DedupeResiduals` 按 `(Confidence, Evidence)` 强序保留更强证据并保留 `RequiresConfirmation`；`ForBundle` 仅在 `Confidence == Certain && Evidence == EvidenceUnknown` 时补充 `EvidenceExactBundleID`，显式弱证据不会被覆盖升级。
  - `residualDisposal` 仅对 `Confidence == Certain && Evidence == EvidenceExactBundleID` 且具备精确 `Owner()` 的纯缓存/日志/最近记录目录使用 `Permanent`；`residualRelaxDatabaseGuard` 同样要求 `EvidenceExactBundleID`。其余项与所有 Windows 文件残留均保留在 `RecycleBin`。
- **计划与执行器严格一致（[apps_residual_clean_windows.go](internal/residuals/apps_residual_clean_windows.go)）**：`dispose` 适配器必须按传入 `Disposal` 分发，不再静默忽略。
- **跨进程实例锁与卷级索引文件锁（[single_instance_unix.go](internal/platform/single_instance_unix.go)、[disk_index_cache.go](internal/diskindex/disk_index_cache.go)）**：
  - 非 Windows GUI 启动除 MyGo 锁外同步获取 `<dataDir>/QuickCleaner/instance.lock` 排他锁（在 `OnQuit` / `Run` 返回时释放）；
  - `lockDiskIndexVolumeWrite` 在写路径（`persist` 与 spill 发布）先完成前置校验并确保缓存目录存在后，再附加 `base + ".lock"` 跨进程锁并在锁超时时 fail-closed 返回错误；只读 `Load` 仅持进程内 `lockDiskIndexVolume` 锁，绝不创建或写入任何文件（含 `.lock`）。正式索引缺失时只读回退到有效的 retired 备份，不抢占仍在发布中的正式路径；下次持锁写入再发布正式索引。
  - [disk_index_cache_prune.go](internal/diskindex/disk_index_cache_prune.go) 的 `PruneOrphansKeeping` 逐卷非阻塞获取同一写锁，忙则整组跳过，持锁重新枚举后才回收，防止误删先于索引发布的 coverage 文件。保留锁文件，避免旧锁仍有等待者时新建不同 inode 的锁。
- **日志按崩溃与关闭刷盘（[log.go](internal/core/log.go)）**：去掉逐行 `Sync()`，保留 `0600` 权限与轮转，在 `LogPanic`、日志关闭及 `Root.Close` 时调用 `SyncProductLog`。
- **消除包级全局 plist reader 状态**：`macResidualEvidence.readPlist` 显式注入替代测试对全局 `launchAgentReader` 的篡改。

## Alternatives considered

- 仅靠约定不在规则中新增直删源、不加 `OwnershipEvidence`：无法阻止后续重构或新来源把模糊匹配当成 `Certain` 送入永久删除或数据库放松通道，拒绝。
- 只在 `DiskIndexCache.Load` 无条件 `MkdirAll` 后加文件锁：会破坏「只读查询绝不创建缓存目录」的契约，拒绝。

## Consequences

- 只有具备独立精确 Bundle ID 证据的纯缓存/日志残留会直接释放空间；显示名、slug 碰撞、孤儿推断与所有用户数据始终保持可恢复。
- 不同签名/运行方式的两个 QuickCleaner GUI 实例无法同时踩踏同一个配置与磁盘索引目录。

## Verification

- `internal/residuals/apps_residual_clean_test.go::TestOwnershipEvidenceMatrixForDisposalRelaxationAndMacScan`
- `internal/residuals/apps_residual_clean_windows_policy_test.go::TestWindowsResidualExecutorMatchesPlanDisposal`
- `internal/diskindex/disk_index_cache_test.go::TestDiskIndexCacheReadOnlyLoadNoLockAndWriteLockContention`
- `internal/diskindex/disk_index_cache_prune_test.go::TestDiskIndexCachePruneSkipsPublishingVolumes`
- `internal/diskindex/disk_index_test.go::TestDiskIndexCacheRecoversRetiredBaseAndPreservesOnPrune`
- `internal/platform/file_lock_unix_test.go::TestAcquireFileLockContentionAndUnixSingleInstance`
