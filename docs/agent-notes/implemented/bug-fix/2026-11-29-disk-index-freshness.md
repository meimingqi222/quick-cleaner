# Agent Note: 只有成功索引刷新才能恢复当前覆盖

Status: implemented

## Problem

后台回放遇到访问失败或日志重置时，`Advance` 返回错误，`Peek` 却继续把旧树标为最新。整理页优先读 UI 持有的树时，也可能绕开卷索引已知的过期状态。只为估算而读入的冷缓存同样还没经过实时验证。

## Decision

`internal/diskindex/disk_index.go` 在卷锁内发布共享树的浅副本，给未验证的冷缓存和后台刷新失败的快照标记 `Stale`。主动取消保留已有状态。成功回放可清除过期标记，未交付的历史仍由 `Incomplete` 表示。只变更内存状态时沿用原有磁盘检查点。

`internal/app/declutter.go` 在共享 owner 可用时，从 worker 查询它的当前快照，过期、未追平或正在刷新时回退实时扫描。

## Alternatives considered

由 UI 另记一次刷新结果会让前台树和后台卷状态继续分歧。丢弃旧树会让搜索和大小估算失去可用数据，也会丢掉下一次回放所需的上下文。

## Consequences

后台发现日志重置后，整理页使用实时扫描。显式索引刷新仍负责整卷重建，搜索与磁盘页可以继续展示旧索引并提示重新扫描。

## Verification

- `internal/diskindex/disk_index_test.go::TestDiskIndexBackgroundFailureMarksSnapshotStale`
- `internal/app/declutter_prune_test.go::TestDeclutterIndexSelectionRejectsStaleAndReusesFreshSearchTrees`

Proved: 自然红跑中，访问失败和日志重置两种情况均未发布过期快照，见 `docs/agent-notes-evidence/2026-11-29-disk-index-red.log`。修复后 focused 回归验证旧快照不可变、保留原树且成功回放能清除过期标记。
