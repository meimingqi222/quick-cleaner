# Agent Note: MSI 套件恢复卸载——用 Windows Installer 事实层重建损坏的官方卸载链，不用删除文件兜底

Status: implemented

## Problem

VS2012 这类 MSI/Burn 套件在 ARP 里只剩几十条 `SystemComponent=1`、`NoRemove=1`、没有 `UninstallString` 的隐藏组件登记，原 Burn bootstrapper 缓存（`C:\ProgramData\Package Cache\{...}v11.0.50727`）已经丢失。结果是：登记列表里没有一个真实套件条目，开始菜单的 `devenv.exe` 快捷方式反而被当成 397 KB 的孤立「未登记应用」，用户面对 1.74 GiB 的安装树没有任何有效卸载入口。清理软件遇到这种「官方卸载链损坏」的大型套件，既不能假装它不存在，也不能把快捷方式外推成父目录删除授权（P14）。

## Decision

借鉴 microsoft/VisualStudioUninstaller（MIT）的「bundle → stale MSI → 缓存包清单」架构，但只取架构不取行为：不做 scorched-earth、不用 `IGNOREDEPENDENCIES=ALL`、不硬删固定目录和注册表 hive、不直接消费它的 .bin 数据。

- `internal/platform/msi_windows.go` 是 MSI 事实层：`MsiEnumProductsW` 枚举 Windows Installer 真实产品（隐藏组件也在其中，ARP 不是事实源），`MsiGetProductInfoW` 取 `LocalPackage` 等属性，`ValidateMSIProduct` 打开缓存 MSI 的 `Property` 表核对 `ProductCode` 一致才算 `CachedPackageValid`。事实层只出事实，不出删除授权。
- `internal/residuals/apps_suite.go` 用小型可审计的内置 profile（`builtInSuiteProfiles`，当前只有 `microsoft-visual-studio-2012`）按发布者 + 版本前缀 + 名称 token 把组件聚合成一个套件行；profile 只决定归组与编排顺序（语言包/资源 → 周边工具 → 设计器组件 → 版本核心 → prerequisites），不授权删文件。`Shared`/`Never` 角色留给共享运行库，当前实现直接靠名称 token 不匹配把它们挡在套件外。全部核心产品的缓存 MSI 都在且校验一致才是 `SuiteRecoveryMSICache`，否则是 `SuiteRecoveryIncomplete` 且不可卸载。
- `internal/residuals/apps_inventory_windows.go` 把套件行加进列表，按产品码删除已被套件覆盖的 ARP 行；套件 `InstallLocation` 覆盖 `devenv.exe` 快捷方式目标，它不再列成孤立未登记应用（覆盖只丢重复列表项，不授予任何删除权）。
- `internal/residuals/apps_suite_uninstall.go` 是恢复卸载执行器：每个组件执行前用 `platform.ReadMSIProduct` 重新枚举刷新缓存校验（不信扫描期结论，与 P37 一致），以参数数组调 `msiexec.exe /x {ProductCode} /passive /norestart`（不解析、不复用登记里的 `/I` 维护命令）；exit 0/1605 不算成功，必须等 Windows Installer 状态里产品消失（连读两次）才进下一步；3010 类型化成 `SuiteRebootRequiredError` 停止后续；任一步失败即停，已完成的组件不回滚也不谎称没变化，永不回退删除文件（P20）。
- `internal/app/uninstall_notice.go` 把四类套件错误类型化成双语提示（P86），说明已停止、未用删除文件兜底、已完成组件不回滚。

MSI 直卸明确标注为「恢复式官方卸载」，不冒充与原始 Burn 编排完全等价——UI 确认框的 detail 文案如实说明这一点。

## Alternatives considered

- 下载几个 GB 的原始安装程序或内置它：体积、授权、版本漂移、VS2012 已停服下载源不稳定，全部否决；`C:\Windows\Installer` 的缓存 MSI 才是现实链路。
- 直接集成 VisualStudioUninstaller：它是重装系统前的 last-resort 烧除工具，共享 UpgradeCode 会连坐破坏其他 VS 版本，且明确不支持 VS2012（issue #18），只能借鉴不能照搬。
- 用 `MsiEnumProductsExW` 逐上下文枚举：实机上按索引间歇返回 `ERROR_INVALID_PARAMETER`，枚举在随机位置提前终止（同一进程多次跑结果 63/124/498 不等）；传统 `MsiEnumProductsW` 也不能免疫，但整轮重启枚举代价极低且实测稳定收敛到 498，所以保留重试而不是改用 Ex 版本或接受部分清单——部分清单会静默漏掉套件组件，导致套件根本不出现。
- 不验证缓存 MSI 的 ProductCode：`LocalPackage` 文件存在不代表还是同一个产品的包，损坏登记正是本功能的场景，必须打开 Property 表核对。
- 卸载后直接扫文件残留冒充完成：违反 P20，否决。

## Consequences

VS2012 在列表里显示为一个带大小的套件行（实测 1.87 GB），可执行恢复卸载；缓存缺失时显示为不可卸载而非假装能卸。MSI 枚举在损坏登记的机器上可能跑最多 4 轮，扫描成本略增但实测为秒级。共享运行库（VC++ runtime、SQL Server Compact、.NET）不进套件、不被批量直卸，可能被新版 VS 或其他软件继续使用的组件不受波及。以后新增套件 profile 时，必须先确认归组证据（发布者+版本+名称 token 或 bundle 结构证据），并为「同名不同代产品不能混入」写反例测试。

## Verification

- `internal/residuals/apps_suite_test.go::TestVisualStudio2012SuiteAggregatesOnlyCuratedMSIFamily`（含 VS2013 与 VC++ runtime 反例、排序）
- `internal/residuals/apps_suite_test.go::TestVisualStudio2012SuiteIncompleteWhenAnyCacheInvalid`
- `internal/residuals/apps_suite_test.go::TestSuiteInstallLocationCoversShortcutDiscoveredExecutable`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryExecutesExactProductCodesAndVerifies`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryStopsOnFirstFailedStep`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryRefreshesCacheValidationBeforeExecution`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryDoesNotTrustExitZero`

Proved: 两次制造型红跑。撤掉每步后的 `waitMSIProductGone` 核验，`TestSuiteRecoveryDoesNotTrustExitZero` 红成 `err=<nil>, want SuiteStepIncompleteError`，见 `docs/agent-notes-evidence/2026-11-30-msi-suite-verify-red.log`；撤掉执行前的缓存有效性复核，`TestSuiteRecoveryRefreshesCacheValidationBeforeExecution` 红成 `err=<nil>, want SuiteCacheInvalidError`，见 `docs/agent-notes-evidence/2026-11-30-msi-suite-cache-red.log`。恢复后 7 条同 focused 测试全部转绿，见 `docs/agent-notes-evidence/2026-11-30-msi-suite-green.log`。

实机证据：本机 VS2012 场景下 `ReadMSIProducts` 稳定枚举 498 个产品（重试前 intermittently 在随机索引返回 87），套件聚合出 4 个有序核心组件、缓存全部有效（missing=0），套件行大小 1872381548 字节；未在此会话中真实执行卸载。
