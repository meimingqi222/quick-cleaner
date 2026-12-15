# Agent Note: 套件产品卸载完后必须保留残留待清理行，否则残留扫描永远无法再触发

Status: implemented

## Problem

2026-11-30 真机走完 VS2012 套件恢复卸载后发现闭环断裂：卸载完成时程序按惯例 `dropAppFromList` 删除列表行；而套件行的存在依据是 MSI 产品登记，产品卸完后下次扫描聚不出任何行（真机 probe 确认 suite row 消失）。此时用户若关闭残留复核面板，1.7 GB 安装树和注册表残留就在盘上，但 Windows 没有孤儿残留扫描（macOS 才有），应用列表里没有任何入口可以再次触发残留扫描——残留永久搁浅。

## Decision

`internal/residuals/apps_suite.go` 的套件聚合增加 `SuiteRecoveryUninstalled` 状态：当 profile 匹配的 MSI 产品全部消失、但 profile 的强安装证据（`InstallDirs`）仍在盘上时，仍然产出套件行。该行的语义与正常套件行严格区分：

- `State = SuiteRecoveryUninstalled`，`CanRecover()` 为 false，卸载按钮不可用，核心执行器同样拒绝（双重保险）；
- `InstallLocations` 照常填充，行的大小测量、残留扫描输入与卸载前一致；
- 行存在的唯一目的是让已有的通用「扫描残留」动作（`scanResiduals`，不依赖卸载入口）仍然可达。UI 的残留扫描按钮本来就不以 `CanUninstall` 为条件，无需改动。

残留清理完成后安装证据消失，下一次扫描行自然消失——行的生命周期由盘上事实驱动，不需要任何额外状态记录。纯 Windows 语义：MSI/Burn 套件层本来就只在 Windows 编译（`msi_other.go` 在其他平台是空实现），macOS 的孤儿残留问题由既有的 orphan 机制覆盖。

## Alternatives considered

- Windows 通用孤儿残留扫描：是更大的独立特性，扫描范围、归属证据和性能都要重新设计，不能解决用户眼前这次搁浅。
- 把冻结的残留扫描结果持久化以便恢复：引入跨会话状态和过期失效问题，而残留事实本来就在盘上，重新扫描比恢复快照更诚实。
- 卸载完成后不删行、留在内存里：只覆盖当前会话，重启应用后依旧搁浅。

## Consequences

套件恢复卸载形成完整闭环：卸载 → 残留复核 → 可随时中断 → 行仍在 → 再次扫描清理 → 行消失。代价是已卸载套件的行会在列表里持续到残留清完为止——这是诚实呈现（残留确实还在），不是噪声。后续新增套件 profile 时无需任何额外处理即可获得同样行为。

## Verification

- `internal/residuals/apps_suite_test.go::TestSuiteRowSurvivesProductRemovalWhenInstallEvidenceRemains`
- `internal/residuals/apps_suite_test.go::TestSuiteRowGoneWhenNoProductsAndNoEvidence`

Proved: 制造型红跑。注入式重构后、行为实现前，测试红成 `suites=0, want 1 residual-pending row`，见 `docs/agent-notes-evidence/2026-11-30-suite-residual-row-red.log`；实现后两条同 focused 测试转绿，见 `docs/agent-notes-evidence/2026-11-30-suite-residual-row-green.log`。真机复验：VS2012 全部产品卸载后，套件行以 state=3（Uninstalled）、canUninstall=false、指向留存安装目录的形态重新出现在聚合结果中。
