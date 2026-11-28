# Agent Note: macOS 卷排序与健康概览优先显示系统主硬盘

Status: implemented

## Problem

在 macOS 上，`groupMacVolumes`（`internal/platform/volume_group.go`）只按卷总容量降序排列，应用层 `loadVolumes`（`internal/app/disk.go`）直接取 `rows[0]` 填充状态页「健康概览」与「磁盘」卡片的 `DiskTotal`/`DiskFree`、首页 `DiskSize` 以及磁盘分析默认选中卷。

当用户外接容量大于内置 SSD 的移动硬盘（例如 2 TB 外接 APFS/HFS+ 硬盘配 500 GB 内置盘）时，外接盘会排到 `rows[0]`，导致「健康概览」显示的是移动硬盘的可用空间与空间不足告警，而不是用户关心的系统主硬盘。

## Decision

1. **平台层主卷置顶**：`internal/platform/volume_group.go` 的 `groupMacVolumes` 排序优先将 macOS 系统根卷（`mount == "/"`）排在第一位，其余卷继续按总容量降序、挂载点字典序排列。这样托盘浮窗、卷下拉列表和默认顺序都以主硬盘为先，同时完整保留 APFS 设备身份归组与系统辅助卷标签过滤。
2. **应用层显式选主盘**：`internal/app/disk.go` 新增 `systemVolumeMount` / `primaryVolumeRow`，在 `loadVolumes` 中显式匹配当前系统主盘（macOS/Linux 为 `/`，Windows 为 `SystemDrive` 默认 `C:\`，未命中时才回退 `rows[0]`）来驱动 `r.status.DiskTotal`/`DiskFree`、`r.dashboard.DiskSize` 及初始 `r.disk.Volume`。`setVolumeSpace` 也仅在刷新主盘空间时同步更新状态页主硬盘读数，避免操作外接盘后把外接盘数据写进健康概览。

## Alternatives considered

- **只改 `internal/app/disk.go`，不改 `groupMacVolumes` 排序**：托盘浮窗（`internal/ui/tray_overview.go`）和磁盘分析卷下拉列表里，大容量外接盘仍会排在内置主硬盘前面，体感割裂。
- **直接过滤掉 `/Volumes/*` 外接盘**：会破坏用户主动在磁盘分析里扫描外接硬盘或从托盘查看外接盘容量的能力；问题在于默认与健康概览的主盘归属，而不是隐藏外接盘。

## Consequences

- macOS 外接更大容量的移动硬盘时，「健康概览」、状态页「磁盘」卡片、首页磁盘容量和磁盘分析默认卷始终对应系统主硬盘 `/`。
- 托盘浮窗与卷选择器中主硬盘排第一位，其他外接盘仍按总容量降序紧随其后。
- 清理或剪枝外接盘时不会覆盖健康概览的主盘空间；清理主盘后会同步刷新主盘读数。

## Verification

- `internal/platform/volume_test.go::TestVolumeSnapshotRecoveryGroupingAndDistinctDevices`
- `internal/platform/volume_test.go::TestVolumeMacRootRanksBeforeLargerExternalVolume`
- `internal/app/disk_volume_test.go::TestStatusDiskOverviewPrefersSystemVolumeOverLargerExternal`
- `internal/app/disk_volume_test.go::TestStatusDiskOverviewMatchesNonFirstSystemDrive`

Proved: TDD 先红。修复前 `TestVolumeSnapshotRecoveryGroupingAndDistinctDevices` 与 `TestVolumeMacRootRanksBeforeLargerExternalVolume` 将更大容量的 `/Volumes/Large`、`/Volumes/External` 排在 `/` 之前而失败，`TestStatusDiskOverviewPrefersSystemVolumeOverLargerExternal` 报 `default disk volume = .../External, want internal Macintosh HD`，红跑日志见 `docs/agent-notes-evidence/2026-11-29-mac-primary-volume-red.log`。修复后同组测试全部转绿，见 `docs/agent-notes-evidence/2026-11-29-mac-primary-volume-green.log`。

Pitfalls checked: 核对 P64（保留 APFS `containerDeviceKey` 全层 `sN` 剥离与系统卷标签过滤，不按容量去重）、P98/P134（`setVolumeSpace` 仅写入系统实测值，不破坏剪枝等待搜索读者退出）、P137（未改动大文件过滤）。
