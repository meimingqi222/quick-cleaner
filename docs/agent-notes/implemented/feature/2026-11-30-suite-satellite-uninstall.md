# Agent Note: 套件卫星组件必须随宿主一体卸载，残留扫描必须有所有权闸门

Status: implemented

## Problem

2026-11-30 真机走完 VS2012 核心卸载后发现：一批同代卫星组件仍登记在册——`NuGet - Visual Studio 2012`（版本 2.x）、`WCF Data Services Tools for Visual Studio 2012`（5.x）、`用于 SQL Server Compact 4.0 的 VS2012 工具`（4.x）、`PreEmptive Analytics`（发布者甚至不是微软）。它们不是损坏安装（登记健康），但宿主 IDE 消失后纯属永久垃圾。更危险的是：它们的文件就落在套件安装树内（`PreEmptive Solutions` 子目录 11.2 MB），若用户在残留清理里一键删树，就会把这些在册产品的文件删掉——人为制造出一批新的损坏安装，正是套件恢复功能要消灭的状态。

首版归组只认「发布者 + 版本前缀 11. + 名称 token」：卫星的版本号属于卫星自己的谱系（与宿主版本毫无关系），PreEmptive 连发布者都不同，全部被漏。这不是识别失败，是证据模型缺了一层。

## Decision

**卫星档（`SuiteProductSatellite`）与两档成员模型**，实现在 `internal/residuals/apps_suite.go`：

1. 卫星只能搭核心的便车，**没有核心匹配时卫星证据不得单独创建套件**；否则其他代安装带来的名字含旧代标记的组件会凭空造出宿主恢复行。卫星证据两类：(a) 发布者与套件一致且名称含**代际专属**子串（`visual studio 2012` / `visual studio 11`——子串匹配天然不会误中 2013/2022 代）；(b) 人工审计的 satellite rule（发布者 + 名称 token，目前仅 `PreEmptive Solutions` + `preemptive analytics`）。共享运行时（SQL Server Compact 4.0 本体、VC++ runtime）永不进名单——同一产品族里集成工具该带走、运行时绝不能碰，这种分辨没有通用算法，只能人工审计。
2. 执行序列 = 卫星先行 + 核心随后（`RecoveryProducts` 先排卫星）。卫星虽是健康产品，但它们是 Burn 链式安装的同批 MSI，走同一条 `IGNOREDEPENDENCIES=ALL` + 逐步核验路径——不是绕过，是复用已验证机制。卫星失败同样失败即停：静默跳过会重新制造本设计要消除的残留。
3. 卫星版本号不参与套件版本显示（4.x/2.x 会污染 11.x）。
4. **残留所有权闸门**（`apps_residual_windows_policy.go`）：扫描套件残留时重新枚举 MSI 产品，凡 profile 认领的家族成员（核心或卫星）仍在册，安装树从 Certain 降为 Possible——永不默认选中；处置前的硬闸门也重新查询同一家族登记，哪怕套件行因没有核心而不携带卫星产品，只要仍存在会随套件卸载的核心/卫星 MSI 就拒绝删文件（包括未进入 Burn chain、因而不在扫描时套件快照里的卫星）；保留下来的 shared MSI 是独立机器组件，不得反向冻结整套残留清理；精确 Burn 证据已标 shared 的产品码即使名字符合卫星规则，也从孤立卫星硬闸门中排除。闸门只覆盖 profile 已知的家族；对未知产品不做虚假检测（MSI InstallLocation 几乎总是空，组件级反向映射成本高且脆）。

## Alternatives considered

- 放宽核心版本前缀匹配来抓卫星：会把不想关的产品拖进强制卸载序列，错误方向比漏抓危险得多，否决。
- 卫星卸载失败跳过、继续核心：违反失败即停哲学，且半状态无法向用户解释，否决。
- MSI 组件级文件反向映射做「真实」树内所有权检测：需打开每个在册产品的缓存 MSI 解析 Component/File 表，工程量大且脆；profile 闸门已覆盖真实风险场景，边际收益不抵成本。
- 卫星作为可勾选项而非默认包含：用户视角它们就是套件的一部分，分开呈现只会制造「为什么没卸干净」的困惑；误判代价由人工审计名单控制。

## Consequences

套件卸载形成真正的一体闭环：卫星（先行）→ 核心 → 残留（此时树内再无在册产品，闸门放开，整树 Certain 可清）。吸收机制按产品码去重是现成的——卫星入组后自动从普通应用列表消失，不会在两个地方重复出现。代价：扫描套件残留时多一次 MSI 枚举（几秒，P142 的重试轮数）；卫星名单是人工知识，新增套件家族时需同样调研。

## Verification

- `internal/residuals/apps_suite_test.go::TestVisualStudio2012SuiteGroupsGenerationAndCuratedSatellites`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryUninstallsSatellitesBeforeCore`
- `internal/residuals/apps_residual_windows_test.go::TestSuiteInstallTreeDemotedWhileFamilyProductsRegistered`
- `internal/residuals/apps_suite_test.go::TestVisualStudioSatellitesWithoutCoreDoNotCreateSuite`
- `internal/app/native_windows_test.go::TestSuiteResidualCleanupBlockedWhileFamilyProductsRegistered`
- `internal/residuals/apps_suite_test.go::TestOrphanedSatelliteGateIgnoresSharedMSI`
- `internal/residuals/apps_suite_test.go::TestOrphanedSatelliteGateStillAppliesBesideRecoveredSuiteProducts`
- `internal/residuals/apps_suite_test.go::TestOrphanedSatelliteGateExcludesExactSharedProducts`

Proved: TDD 红证据——归组红 `docs/agent-notes-evidence/2026-11-30-suite-satellites-red.log`（卫星未入组、核心先于卫星执行），闸门红 `docs/agent-notes-evidence/2026-11-30-suite-residual-ownership-gate-red.log`（在册时树仍为 Certain=1）；实现后同 focused 测试全绿。反例全部取自参考真机真实产品名：`Entity Framework Tools for Visual Studio 2022`、`VS2010 Tools for Office Runtime`、`SQL Server Compact 4.0 运行时`、VS2022 `Setup WMI Provider` 均被锁在组外。真机复验：6 个卫星全部入组、缓存校验有效、套件行恢复可卸载；残留扫描中安装树在卫星在册期间正确降级 Possible，其余 1271 项归属不变。后续 VS2013/2015 实机暴露另一类证据：`Visual Studio 2012 Verification SDK` 可由后续代安装带入，卫星-only 曾凭空生成 VS2012 恢复套件；红绿证据见 `docs/agent-notes-evidence/2026-11-30-satellite-core-gate-red.log` / `2026-11-30-satellite-core-gate-green.log`；处置闸门制造型红绿见 `docs/agent-notes-evidence/2026-11-30-family-cleanup-gate-red.log` / `2026-11-30-family-cleanup-gate-green.log`；shared MSI 不得阻断清理的制造型红绿见 `docs/agent-notes-evidence/2026-11-30-orphan-shared-gate-red.log` / `2026-11-30-orphan-shared-gate-green.log`；chain 外卫星红绿见 `docs/agent-notes-evidence/2026-11-30-orphan-chain-gate-red.log` / `2026-11-30-orphan-chain-gate-green.log`；精确 shared 排除红绿见 `docs/agent-notes-evidence/2026-11-30-orphan-exact-shared-red.log` / `2026-11-30-orphan-exact-shared-green.log`。
