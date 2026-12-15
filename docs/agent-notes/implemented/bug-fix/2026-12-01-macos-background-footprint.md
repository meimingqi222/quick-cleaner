# Agent Note: macOS 后台子进程改用 posix_spawn 且有序压实流式写入映射文件

Status: implemented

## Problem

在 macOS 上构建过磁盘索引缓存后，QuickCleaner 后台常驻的 `Physical footprint`（活动监视器「内存」列）会长期停在 900 MB–1 GB。根因由两个机制叠加：

1. 后台每 15 分钟 `DiskIndex.Advance()` 触发压实（`publishBase`）时，`encodeOrderedDiskIndex` 在 Go 堆内同时持有输出缓冲（296 MiB）、`pool`（62 MiB）、`names map[string]uint32`（218 万个堆拷贝 `string` + map 桶）与 `baseNames`、`order`/`remap`/`offsets`，在 768 万节点索引上把 Go 堆峰值推到 623–966 MiB。
2. Go 在 macOS 上的 `os/exec.Command` 走 `fork()+execve()`。只要后台任意命令（每 30 分钟的 `orphanSweep` 调用 `lsregister`/`mdfind`/`plutil`，或 `/Applications` 变动触发的 `plutil`）在脏页尚未归还 OS 时执行 `fork()`，XNU 内核会把父进程所有脏 Go 堆 arena 标为 `SM=COW`；此后即便 `ReleaseMemoryToOS()` 执行 `runtime.GC(); debug.FreeOSMemory()`（Darwin 上调用 `madvise(..., MADV_FREE_REUSABLE)`）且 `HeapAlloc` 归零，XNU 也不会扣减这些 `SM=COW` 页的 `Physical footprint`，高水位被永久钉死直到进程退出。

## Decision

1. `internal/platform/process_tree_darwin.go` 在 macOS 上通过 `purego` 绑定 `/usr/lib/libSystem.B.dylib` 的 `posix_spawn` 启动 `RunCommandTree` / `RunCommandTreeContext` 子进程（替代 Go 的 `fork()+execve()`，同时保持 `CGO_ENABLED=0` 可编译），继续使用 `POSIX_SPAWN_SETPGROUP`（独立进程组 `pgid=0`）与 `POSIX_SPAWN_CLOEXEC_DEFAULT`、`POSIX_SPAWN_SETSIGDEF | POSIX_SPAWN_SETSIGMASK`、`posix_spawn_file_actions_addchdir`（回退 `_np`），保留 P46 进程树超时终止与管道截止语义；`internal/core/scan_providers.go` 的 `readPlistJSON` 也统一改走 `platform.RunCommandTree`。
2. `internal/diskindex/disk_index_cache_format.go` 新增 `publishOrderedBaseMapped`，`internal/diskindex/disk_index_cache.go` 的 `publishBase` 对 parent-first 树优先将其直接流式写入 `mapSpillOutput` 映射的临时文件（v7 names-trailing 布局），用无指针开放寻址表 `mappedNameTable`（`[]uint32`）零 `string` 拷贝地对映射池就地去重，并在 `csOff` 上原地填充 CSR 孩子列表后右移恢复，完成后 `unmapSpillOutput`（`MADV_DONTNEED` + `Munmap`）并按 coverage-first 协议原子发布。forward-parent 树与不支持映射的平台仍回退到 `encodeDiskIndex`。

## Alternatives considered

- 仅提高 `DiskIndexDeltaCompactThreshold` 或暂停后台 15 分钟 ticker：无法消除首次/后续压实或前台扫描时的 ~900 MiB 峰值，且只要后台 `exec.Command` 撞上任意一次高水位就会永久钉死 `Physical footprint`。
- 把 `encodeOrderedDiskIndex` 的内存编码接口改成 mmap：会破坏 `encodeDiskIndex` 的纯内存字节切片契约与 `TestOrderedBaseEncodingDoesNotBuildAChildMatrix` 逐字节对照；在 `publishBase` 边界切入流式映射既保留原内存接口又覆盖所有磁盘发布路径。
- 在 `ReleaseMemoryToOS` 里手调 `MADV_DONTNEED`：在 macOS 上 `MADV_DONTNEED` 不释放匿名页的 `Physical footprint`，且仍无法绕开 `SM=COW` 钉死问题。

## Consequences

- macOS 后台运行 `RunCommandTree` 不会将 Go 堆 arena 变为 `SM=COW`，`debug.FreeOSMemory()` 可稳定把 `Physical footprint` 回收至基线。
- 已有序索引压实不再在 Go 堆中物化完整输出缓冲和数百万文件名字符串，30 万节点压实堆分配从 31.3 MiB（输出文件的 2.87×）降至 5.17 MiB（输出文件的 0.47×），768 万节点压实峰值从 ~623–966 MiB 降至 ~60 MiB 级且全为无指针切片。
- `publishOrderedBaseMapped` 输出的是 v7 已支持的 names-trailing 布局（与 `BuildMacWalkSpillIndexWatermark` 相同），不改变 v7 格式兼容性和 coverage sidecar 发布顺序。

## Verification

- `internal/platform/process_tree_darwin_test.go::TestRunCommandTreeDarwinUsesPosixSpawnWithoutPinningFootprint`
- `internal/platform/process_tree_darwin_test.go::TestRunCommandTreeDarwinContract`
- `internal/diskindex/disk_index_cache_overrides_test.go::TestCompactedBaseStreamsViaMappingWithoutMaterializingIndex`

Proved: manufactured red for posix_spawn guard — temporarily routing `startCommandTree` in `internal/platform/process_tree_darwin.go` to `startExecCommandTreeFallback` (`cmd.Start()`) and running `go test -v -count=1 ./internal/platform -run TestRunCommandTreeDarwinUsesPosixSpawnWithoutPinningFootprint` failed with `phys_footprint stayed pinned after RunCommandTree + FreeOSMemory: before=5096072 peak=139707136 after=139903768 reclaimed=0`; after restoring `posix_spawn`, the same test passed with `before=4 MiB peak=132 MiB after=6 MiB reclaimed=126 MiB`. Manufactured red for streaming compaction guard — temporarily disabling `publishOrderedBaseMapped` in `internal/diskindex/disk_index_cache.go` and running `go test -v -count=1 ./internal/core -run TestCompactedBaseStreamsViaMappingWithoutMaterializingIndex` failed with `compaction allocated 31305184 bytes on Go heap for a 10923344-byte base (expected streaming mmap < base size)` (2.87x base); after restoring, the same test passed with `base=10923344 bytes allocated=5169392 bytes (0.47x base)`.
