# Agent Note: Burn 链式 MSI 直卸必须带 IGNOREDEPENDENCIES=ALL，否则退出码 0 的假成功什么都没卸

Status: implemented

## Problem

2026-11-30 真机首次执行 VS2012 套件恢复卸载：第一个组件「Microsoft Visual Studio 2012 Devenv 资源」`msiexec /x` 退出码 0，Windows 事件日志（MsiInstaller 1034/11724）明确写「Windows Installer removed the product / 删除成功或错误状态: 0」，但两分钟后 `MsiGetProductInfoEx` 机器上下文仍能取到产品名、注册表 `Installer\UserData\S-1-5-18\Products` 登记完整无缺。我们的逐步核验正确拦停（`SuiteStepIncompleteError`），但卸载本身一步都无法真正完成。

## Decision

`internal/residuals/apps_suite_uninstall.go` 的 msiexec 参数加入 `IGNOREDEPENDENCIES=ALL`。

根因（verbose MSI 日志实锤）：VS2012 这类 WiX Burn 链式 MSI 的包内自带防直卸逻辑——`CA_BlockDirectInstall_*` 与 `WixDependencyCheck` 自定义动作。脱离 bundle 直接 `msiexec /x` 时，动作序列在 `WixDependencyCheck`（返回 error 259）处中止，**根本不进入 InstallValidate 之后的任何删除动作**（日志里 `Doing action` 列表到 WixDependencyCheck 为止，没有 RemoveFiles/UnpublishProduct），然而引擎照样 `MainEngineThread is returning 0` 并写成功事件。加 `IGNOREDEPENDENCIES=ALL` 后同一产品登记真正消失（`Test-Path` False）。这正是微软 VisualStudioUninstaller 命令行里该参数存在的原因；首版设计把它当作可省略的激进选项，真机证据证明它是必需品。

安全性边界不因此放松：`IGNOREDEPENDENCIES=ALL` 只作用于经过 profile 归组的核心套件产品，共享运行库本来就不进套件；依赖检查本来的保护对象（其他 bundle 还引用这个包）在恢复场景里已经不成立——bundle 自身已损坏丢失，且我们本来就按依赖顺序卸载整个套件家族。

## Alternatives considered

- 保持不带该属性、把「核验不通过」当作最终行为：所有 Burn 链式套件恢复卸载永远死在第一步，功能等于不存在。
- 先尝试不带、失败后自动加带重试：第一次尝试会产生系统还原点、12 秒的虚假事务和误导性事件日志，且「失败」只能靠 2 分钟核验超时识别，每个组件白等两分钟；没有任何好处。
- 只在 VS2012 profile 上加该属性：属性对非 Burn 链式包无害（被忽略），统一携带更简单、少一条分叉路径。

## Consequences

Burn 链式 MSI 的恢复卸载真正可用；退出码 0 在 MSI 世界里连「尝试成功」都不代表，每步后的 Windows Installer 状态核验从「额外保险」升级为「核心正确性依赖」——没有它这次会静默假卸全部组件。以后评估任何「卸载执行成功」的信号时，都必须记住 MSI 可以在什么都没做的情况下报告成功。

## Verification

- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryPassesIgnoreDependenciesToMsiexec`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryDoesNotTrustExitZero`

Proved: 自然红跑。真机 VS2012 上不带该属性的 `msiexec /x` 退出码 0、事件日志写「删除成功或错误状态: 0」、但机器上下文登记完整存在，动作序列停在 `WixDependencyCheck`；证据摘录见 `docs/agent-notes-evidence/2026-11-30-msi-noop-uninstall-red.log`（源自 `%TEMP%\msi-devenv-test.log` verbose 日志与注册表复核）。同机同产品加 `IGNOREDEPENDENCIES=ALL` 后登记消失（`Test-Path` False），作为绿色对照同记于该证据文件末尾。单元测试锁定属性必传。
