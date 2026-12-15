# Agent Note: 剪枝过期标记只能由删除时硬链接证据触发，卷级硬链接存在性不携带信息

Status: implemented

## Problem

用户在磁盘透镜删除任意一个文件，界面立刻出现「索引可能已过期 · 重新扫描以更新」。根因链：v7 缓存格式的树不存硬链接关联（`extraParents` 为空），`pruneMayAffectHardLinks` 退化为卷级悲观检查 `FileCountOf(0) != CountUsedFiles()`——而 WinSxS 让每个真实 NTFS 卷永远存在硬链接，于是**任何**剪枝都标记 uncertain → Stale → 横幅。用户删一个 1KB 单链接文件（剪枝在数学上完全精确）也被要求重扫整个磁盘，每次删除都喊狼来了。

## Decision

卷级硬链接存在性对「被剪文件是否多链接」零信息量——它只是无法排除任何可能性的无知表达，而无知不该产生对用户的索求。改为证据驱动：新增 `PruneProof` 三态（Unknown/Exact/MultiLink）贯穿 `PruneGonePaths` ← `DiskIndex.PrunePaths` ← app 剪枝链：

- v7 树 + `PruneProofExact`（删除前探测全部独立文件目标均为单链接）：剪枝精确，不标过期——这是绝大多数删除的走向
- v7 树 + `PruneProofMultiLink`（探测发现多链接或不可检查）：真实不确定，标过期——稀有但诚实
- v7 树 + `PruneProofUnknown`（未探测路径，如垃圾清理流）：保持旧的卷级悲观，不在本次范围内放宽
- 带 `extraParents` 的堆内树：本来就精确，逻辑不变，proof 不影响

探测点在 `requestDiskTargets`（UI 线程，删除确认前）：`platform.FileHasMultipleLinks` 一次零权限句柄打开，仅对独立文件目标；目录目标不探测——目录内容的硬性误差按组合策略静默接受（误差上界=被删多链接文件字节数，卷剩余空间来自实时系统读取而非树，下次扫描自愈），因为逐文件预探测的成本与误差本身不成比例。

## Alternatives considered

- v7 缓存持久化硬链接关联（选项 C）：最正确但动索引格式，工程量不成比例。
- 纯降噪（选项 B，直接不标）：丢失真多链接场景的诚实性；探测成本可忽略，不值得省。
- 目录目标也逐文件预探测：4 万文件的树多 1.5-2 秒删除前摇，而跨边界硬链接在实际用户目录中近乎不存在。
- 未知证据也静默：垃圾清理流会删数千文件，命中硬链接的概率不再可忽略，保守行为在那个场景的成本（一次横幅）与事件规模尚算成比例；留作后续评估。

## Consequences

磁盘透镜删除单链接文件不再出现过期横幅；删除真多链接文件时横幅仍然正确出现。垃圾/整理流行为不变（Unknown 保守）。`FileHasMultipleLinks` 成为平台新原语（非 Windows 为恒 false 桩，非 NTFS 树本就不走此路径）。

## Verification

- `internal/diskindex/disk_mft_test.go::TestDiskIndexPruneProofGovernsV7Uncertainty`（v7 缓存树三态：精确证据→无过期、多链接证据→过期、未探测→保守）+ 既有 `TestDiskIndexPruneOnlyOneMFTLink` 等硬链接测试全绿（带 extraParents 的路径行为不变）

Proved: 制造型红跑——仅撤 `pruneMayAffectHardLinks` 的证据分支恢复卷级悲观，focused 测试红成 `stale = true, want false (proof=1)`（exact-probe-clears-pessimism 用例），证据存于 `docs/agent-notes-evidence/2026-11-30-prune-proof-red.log`；恢复后同 focused 转绿。
