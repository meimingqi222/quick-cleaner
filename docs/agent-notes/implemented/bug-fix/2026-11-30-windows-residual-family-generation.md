# Agent Note: 版本家族共享目录必须按代际证据归属，剥版本号目录匹配会认领其他版本的产品目录

Status: implemented

## Problem

2026-11-30 VS2012 套件卸载后的真机残留扫描列出 1274 项，其中两项「确定」级目录是致命误判：`C:\Program Files\Microsoft Visual Studio` 内容只有 VS2022 的 `2022` 文件夹；`C:\Program Files (x86)\Microsoft Visual Studio` 内容是 `2022`/`Installer`/`Shared`（现代 VS 的共享安装器目录）。用户若批量清理会破坏仍在上面的 VS2022。同时 `C:\ProgramData\Microsoft Visual Studio` 被整目录标「确定」，但它只是家族容器，真正属于 VS2012 的只有 `11.0` 子目录。

## Decision

`internal/residuals/apps_residual_windows_files.go` 新增 `pushFamilyDirectory`：目录名匹配（包括剥掉版本号的 shortToken 精确匹配与 `c.matches` 模糊匹配）命中后，先看目录内有没有**代际标记子目录**（点分数字如 `11.0`/`17.1.2`，或四位年份如 `2022`，见 `windowsResidualGenerationMarker`）：

- 没有任何代际标记：维持原行为（单实例应用的正常目录，如 `Program Files\Notion`）。
- 有代际标记：父目录本身是家族共享容器，**永远不是残留**；只有与本品代际（`windowsResidualGenerations`：Version 的 major.minor + 名称中的四位年份）匹配的子目录才作为残留推送，继承原匹配的置信度。

根因链上还有一环：`DedupeResiduals` 的覆盖去重会让被误认领的父目录遮蔽精确归属的子目录（父覆盖子则子被丢），所以必须在产生源头拦截，不能只修置信度。模糊枚举路径（`LikelyAppDataDir`）同样走代际闸门，否则同一个家族目录会以「可能」级别复活并再次遮蔽子目录。

## Alternatives considered

- 只在套件应用上禁用模糊目录匹配：问题不局限套件——任何名字是家族前缀的版本化产品（Adobe Photoshop 2024 vs Program Files\Adobe Photoshop）都有同样隐患，通用修复才覆盖。
- 把误判项降级为「可能」而不是剔除：降级仍会让父目录遮蔽精确子目录（去重覆盖规则不看置信度），且共享容器根本不该出现——它不是「可能是这个版本的」，是「确定不是单一版本的」。
- 按目录内是否含安装路径引用来判定：要求在扫描期读完整棵子树，成本高且仍分不清共享文件。

## Consequences

家族目录不再被任何版本认领；`ProgramData\Microsoft Visual Studio\11.0` 这类代际子目录首次能被精确列出（以前会被父目录遮蔽）。无代际标记的目录行为完全不变。残留扫描对版本化产品家族（Visual Studio、Adobe、Office 一类）的误伤风险显著下降。`Microsoft Visual Studio 8` 这类代际后缀变体仍以「可能」级模糊匹配出现（正向 concatenated brand 里数字尾巴的边界是另一个问题），但「可能」级不预选，风险可接受。

## Verification

- `internal/residuals/apps_residual_windows_test.go::TestWindowsResidualFamilyDirectoryFollowsGenerationEvidence`（含家族容器反例、11.0 子目录正例、无代际对照组）

Proved: 双重证据。真机自然红：修复前扫描输出 1274 项含 `C:\Program Files\Microsoft Visual Studio`（内容仅 `2022`）等误判，原文存档于 `docs/agent-notes-evidence/2026-11-30-vs2012-residual-family-dir-red.log`；fixture 红跑：新测试在未修复代码上红成 `family container claimed as residual: ...\Program Files\Microsoft Visual Studio (1)` 加 `own-generation child 11.0 missing`，见 `docs/agent-notes-evidence/2026-11-30-family-dir-fixture-red.log`。修复后 fixture 转绿（`docs/agent-notes-evidence/2026-11-30-family-dir-fixture-green.log`），真机复验两个误判目录消失、`ProgramData` 精确到 `11.0` 子目录，见 `docs/agent-notes-evidence/2026-11-30-vs2012-residual-family-dir-green.log`。
