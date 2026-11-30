# Agent Note: 永远不显示用户无法处理的提示——「部分索引」徽章的移除

Status: implemented

## Problem

磁盘透镜页面在索引存在受阻子树时显示鲑鱼色横幅「部分索引」。用户 2026-11-30 明确指出这是垃圾提示：它既不说哪个目录、为什么，也不给任何可执行的动作——扫描本来就需要管理员权限运行，受阻的是系统 ACL 保护目录，用户看完任何事情都做不了。纯事实陈述型状态对用户是噪音。

## Decision

规则写入 `AGENTS.md`：状态横幅、徽章、警告必须附带用户能执行的动作或指向动作的路径；用户看完问「所以呢？我该做什么？」而答案是什么都做不了的提示，要么给它动作，要么不显示。

同日第二例：垃圾清理页的「部分统计」徽章（`junkBadge` + `junkCopy.partial`）。发现式扫描受内部时间预算 `DiscoveryBudget` 限制，超预算即 partial——预算是程序内部常量，用户重扫多少次结果都一样，按收紧后的判据（重扫后仍在）同样是死胡同。`category.Partial` 事实保留在 core，且尺寸行的「≥」前缀保留——它不是提示而是数字精度的诚实表达（下界语义），不构成对用户的索求。

「部分索引」徽章全链路移除：`DiskPage.Partial` 字段、横幅渲染、`diskCopy.partial` 文案、app 层两处赋值（`disk.go` 扫描完成与索引刷新）。`BlockedSubtrees` 采集事实保留在 core（它是索引完整性事实，可供将来可操作化使用），只是不再以不可操作的形式呈现。可操作的横幅保留：`stale`（索引过期 · 重新扫描以更新——动作明确）不受影响。ui-gallery 的 details 演示位改用 stale 横幅。

注意 `internal/ui/junk.go` 的 `category.Partial` 是清理结果的部分完成状态（另一种语义），与本徽章无关，未动。

## Alternatives considered

- 把横幅改得信息更全（列出受阻目录）：信息更全但仍旧不可操作，按规则仍不该显示；且系统 ACL 目录列表对普通用户是进一步的噪音。
- 降级为不醒目的角落小字：不可操作的提示不会因为变小而变得可操作，只是更隐蔽的噪音。
- 保留数据但加「以 SYSTEM 权限扫描」动作：提权超过管理员会带来真实的系统风险面，收益只是多索引几个系统私有目录，不成比例。

## Consequences

用户不再看到无法处理的死胡同提示。`IndexStatus` 目前在生产 app 层无赋值方（仅测试夹具使用），横幅在生产中只在 stale 时出现。规则本身不禁止将来把受阻信息可操作化（例如扫描完成消息中附带可执行建议），但禁止纯陈述。

## Verification

- `internal/ui/disk_page_test.go::TestDiskPageStaleBannerLocalization`（更新后只覆盖 stale 横幅）与磁盘页快照测试全绿；编译期保证：`Partial` 字段已不存在，任何重新引入都会立即构建失败
- `internal/ui/junk_test.go::TestJunkPageSelectionAndIndependentActions` 新增缺席断言：分类带 partial 事实时不得渲染徽章

Proved: 双重证据。磁盘页为需求删除型变更，红状态即用户截图中的「部分索引」横幅（2026-11-30 125159 截图），移除后构建通过、引用清零。垃圾页为制造型红跑：仅恢复 `junk.go`+`junk_i18n.go` 的徽章渲染（保留新测试），focused 测试红成 `dead-end partial badge is back`，证据存于 `docs/agent-notes-evidence/2026-11-30-junk-partial-badge-red.log`；恢复后同 focused 转绿。
