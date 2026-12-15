# Agent Note: NTFS 硬链接剪枝保留上次测得的卷统计

Status: implemented

## Problem

MFT 为每条文件记录保留一个可导航名称，其他链接的父目录参与体积汇总。只删除可导航名称时，剪枝会把仍有存活链接的文件从唯一占用中扣除。v7 缓存保存目录汇总，但没有保留额外链接和父目录的对应关系。

## Decision

`internal/diskindex/disk_tree.go` 对确认消失的路径克隆后剪枝。内存 MFT 树按已知链接的父链判断受影响范围。旧缓存只要存在无法归到单独节点的链接计数，就保守判断。无法准确更新时，展示树保留上次测得的卷统计并标为过期。`internal/diskindex/disk_index.go` 随即撤掉该卷的内存回放资格，下一次显式扫描重新采集。`internal/diskindex/disk_index_cache.go` 拒绝保存这样的展示树。

`internal/app/disk.go` 接收完整剪枝结果并同步页面统计。确认路径消失使用 `Lstat`，悬空符号链接本身仍是存在的目录项。

## Alternatives considered

删除代表名称后把文件移动到另一个链接的父目录需要备用文件名。现有缓存无法提供文件名或验证该链接仍然存在。清理完成时直接整卷重扫会中断磁盘浏览，违反 P98。

## Consequences

无法核算硬链接时，已消失的路径会立即从展示中移除，卷统计在重新扫描前仍是上次的读数。普通文件剪枝继续更新祖先统计和当前浏览位置。磁盘可用空间继续从系统读取。

## Verification

- `internal/diskindex/disk_mft_test.go::TestDiskIndexPruneOnlyOneMFTLink`
- `internal/app/disk_prune_test.go::TestDiskDeletePrunesTreeAndKeepsPosition`
- `internal/app/disk_prune_test.go::TestDiskPruneKeepsDanglingSymlink`

Proved: 最初的 100 B 双链接样例在内存树和缓存树上都把唯一占用降到 0 B，且未标记过期，见 `docs/agent-notes-evidence/2026-11-29-disk-index-red.log`。修复后 focused 回归还覆盖连续剪枝、回放水位和缓存写入拒绝。
