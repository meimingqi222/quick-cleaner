# Agent Note: 去掉「部分索引」横幅，并修复两个制造假缺口的底层 bug

Status: implemented

## Problem

Disk Lens 标题下永久挂着「部分索引」横幅（后改为一行灰色状态），用户
要求彻底消除。深挖后发现横幅只是表象：blocked 列表里有大量**不该出现**
的假缺口。

本机覆盖文件实测 463 个 blocked：314 个 `unreadable`（`/private/var/db/*`
等 root:700 目录，FDA 无权读，正常）、**148 个
`blocked-worker-capacity`（全是正常的用户目录，bug）**、1 个
`malformed-record`（`/dev/fd`，bug）。

## Root causes

1. **枚举槽位非阻塞丢弃**：`diskWalkAcquire` 里进程级 8 槽位信号量用
   `select … default` 抢。增量刷新并发跑 8 个子树（每棵 2 worker，共
   16 个枚举请求），当某棵树 `len(active)==0` 瞬间槽位被兄弟扫描占满，
   排队目录直接标 `blocked-worker-capacity` 丢弃——正常用户目录被漏计。
2. **/dev 伪文件系统**：根卷遍历没排除 devfs；`/dev/fd` 枚举到的是
   socket/VNON 等内核节点，`diskWalkParseRecord` 的 `typ < 1` 把合法
   vtype 0（VNON）判成 malformed，永远卡进 blocked。
3. **UI 错位**：`blocked` 是内部「未知 ≠ 不存在」安全契约（PITFALLS
   P26/P27），被搬到了页面顶部当警告/状态展示。用户无法对任何一项
   采取行动，按 P90「常驻说明不是警告」原则连灰字状态也不该有。

## Decision

- **UI**：`DiskPage.Partial`、橙横幅、灰字 `IndexStatus` 全部删除；
  标题下不再出现任何索引完整性提示。FDA 权限问题继续走顶栏已有的
  权限胶囊入口。
- **platform**：槽位满且本树无 active 时改为受 `hard` 超时约束的阻塞
  等待——只有真的被挂起的枚举饿满一个周期才记 `MacWalkCapacity`，且
  `jammed` 标记避免每个排队任务各等一次；devfs/autofs 伪根
  （`/dev`、`/net`、`/home`、`/automount`、`/Network`）按 mirror
  同等处理跳过；parser 接受 BSD vtype 0..10，特殊节点不计大小。
- **index**：`retryableGaps` 在每次 replay 前对 blocked 目录做活探测
  （`platform.MacWalkGapRetryable`：存在 + 目录 + 非 dataless +
  `open` 成功），通过的注入一次子树重扫（每会话一次，
  `gapRetries` 去重）；EACCES/消失/dataless 零开销跳过。历史缓存里
  的 148 个误标目录由此静默补齐。
- **不落盘原因**：初版把 reason 写进 coverage JSON 的方案已回退——
  活探测比陈旧记录更准，缓存格式保持向后兼容。

## Consequences

用户不再看到任何索引警告。正常目录的体积不再因并发争用被漏计，
`/dev` 不再产生 malformed 缺口；真正不可读的系统目录继续被正确标记
为未覆盖（内部契约不变，CoversSubtree 仍然防误删）。

## Alternatives considered

**保留灰字 `IndexStatus` 计数提示。** 缺口仍是快照——瞬态修复前数字
会一直挂着，和横幅一样扰人；P90 明确常驻说明不是警告，不如彻底移除，
诚实性由行级「系统保护项目」和 Statfs 已用空间保证。

**把 reason 落盘进 coverage JSON 做分类。** 已回退：`os.Open`/`Lstat` 活探测（
`platform.MacWalkGapRetryable`，darwin 加判 SF_DATALESS，linux 同等
checks，windows 恒 false）比一次扫描时的陈旧记录更准（数据落盘的占位
目录可能已物化），也不引入新的缓存 schema 字段。

## Verification

- `internal/platform/disk_walk_test.go::TestDiskWalkAcquireWaitsForSlots`
- `internal/platform/disk_walk_test.go::TestDiskWalkSpecialVnodeTypesParse`
- `internal/platform/disk_walk_test.go::TestDiskWalkPseudoRootsSkipped`
- `internal/diskindex/disk_index_macos_test.go::TestMacDiskIndexRetriesReadableGapOnceAndSkipsUnreadable`
  （`cache.Save` 预置 blocked 快照加载路径，零竞态；覆盖可读 gap 自愈、
  chmod 0 的 EACCES gap 保持标记、已删除的 ghost gap 经存活祖先清除）

Proved: 旧实现下 `TestDiskWalkAcquireWaitsForSlots` /
`TestDiskWalkPseudoRootsSkipped` / `TestMacDiskIndexRetriesReadableGapOnceAndSkipsUnreadable`
全部失败（槽位丢弃正常目录、`/dev` 未过滤、可读 gap 不自愈）；见
`docs/agent-notes-evidence/2026-11-02-partial-badge-red.log`。
修复后 `go test -race` focused + `TestDiskWalk` 全量 pass；见
`docs/agent-notes-evidence/2026-11-02-partial-badge-green.log`。
- `go test -race ./internal/...` 全绿；`GOOS=linux` / `GOOS=windows`
  `go vet` 通过（`macRegisteredLive` 及其测试挪入 darwin 文件，
  `MacWalkGapRetryable`/`MacWalkGapGone` 按 OS 拆分）。
- 实机验证 `MacWalkGapRetryable` 对 `/Library/Caches/com.apple.aned`
  返回 false（EACCES）、对用户 Caches 返回 true；修复后 `/dev/fd`
  vtype-0 记录可解析。输出见
  `docs/agent-notes-evidence/2026-11-02-partial-badge-green.log`。
