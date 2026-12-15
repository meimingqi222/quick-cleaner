# Agent Note: Burn 依赖登记驱动 legacy VS 套件识别，现代 VS 不进入 MSI 直卸

Status: implemented

## Problem

VS2012 的初版套件恢复只靠「发布者 + 版本前缀 + 名称 token」归组。真实安装 VS2013/VS2015 后证明这不充分：同一 Burn bundle 里的很多产品名不含 `Visual Studio <year>`（如 F#、编译器、MSBuild），会漏；反过来 VS2013 安装的 `Microsoft Report Viewer Add-On for Visual Studio 2013` 版本是 11.1，按旧启发式会被错归到 VS2012。VS2017+ 又完全不同：IDE 不是一代一链的 MSI 产品，ARP 指向现代 Visual Studio Installer 的 `setup.exe`，MSI 枚举里只有跨代共享的 Setup WMI/Configuration，把它们套进 legacy MSI 直卸是错误机制。

## Decision

- `internal/platform/apps_registry.go` 保留 Burn bundle 的 `BundleCachePath`/`BundleProviderKey` 事实；`internal/platform/burn_dependency_windows.go` 读取 WiX Burn 官方依赖登记 `HKLM/HKCU:\SOFTWARE\Classes\Installer\Dependencies\<provider>`、默认产品码和 `Dependents` 子键。登记仍只是归组证据，不直接授权删文件。
- `internal/residuals/apps_suite.go` 先用 bundle 记录匹配已审计的 legacy VS profile。缓存 bootstrapper 存在时，bundle ARP 行继续走原始官方卸载命令，不制造重复恢复行；其独占链内 MSI 作为实现细节从列表覆盖隐藏。缓存 bootstrapper 缺失时，用 `Dependents == BundleProviderKey` 的精确产品码组套件，而不是靠名称猜。
- 精确证据仍保守：legacy VS 是 machine bundle，只接受 HKLM/per-machine provider；HKCU 用户可写登记不能扩权；同一产品的所有 provider alias 先合并 dependents 再判断所有权；只要任一 alias 被其他 bundle dependent 引用就标 `SuiteProductShared`。名称启发只保护独立共享运行时：`.NET`、SQL Server 本体/运行时、Portable Library/Multi-Targeting Pack、VC++ runtime；名称明确是 Visual Studio 宿主工具（例如 SQL Server Compact 的 VS 工具）不算共享运行时。shared 产品不进恢复卸载序列，也不因其仍登记而阻断后续残留清理。EXE/非 MSI 包不发明卸载方式。每个候选 MSI 仍走原有缓存 MSI ProductCode 校验；任一核心缓存无效则套件不可恢复。
- profile 只作无 bundle/无依赖登记时的 fallback，并扩展为 VS2012/2013/2015 三代分离。产品名显式提到另一代年份时拒绝归入当前代；已被精确 Burn 证据认领的产品不再进入其他 profile fallback。
- VS2017+ 明确没有 legacy profile。健康实例继续使用 ARP 中官方 `setup.exe uninstall --installPath ...`；如果现代 Installer 本身缺失，当前策略仍是 fail closed，不把共享 Setup MSI 当作 IDE 卸载链。Microsoft 的 `InstallCleanup.exe` 是 last-resort 且按主版本影响所有实例，不能在用户只选一个实例时静默替代。
- 永不回退删除文件、不信任退出码、逐产品事后核验的既有执行器语义不变。
- 2026-12-02：无 Burn 登记回退到 profile 匹配/卫星匹配及登记剥离归属校验时，同样用 `burnSharedProductName` 排除共享运行时；`burnOwnedProductCoverage` 复用 `exactBurnSuiteProducts` 先合并多 alias 的 dependents 且列表覆盖只隐藏非 `SuiteProductShared` 成员；`ReadMSIProductInventory` 返回完整性标志，枚举被取消或中断时保守视为家族仍在册；`MSIProductInstalled` 仅在 `MsiGetProductInfoW` 明确返回 `ERROR_UNKNOWN_PRODUCT` 时报告不存在。

## Alternatives considered

- 只靠继续扩充名称 token/版本前缀：真实矩阵证明既漏 F#/编译器又错收跨代 Report Viewer，否决。
- 对所有 Burn bundle 不做 profile 审核直接通用恢复：依赖登记比名称可靠，但仍可能被损坏/恶意登记误导；先限制在已审计 VS legacy profile，机制本身已写成可复用。
- 自动执行现代 VS 的 `InstallCleanup.exe`：官方文档明确只应在 repair/uninstall 失败后作为最后手段，且可能影响同版本其他实例或其他产品；没有单独的实例级授权语义，否决静默接入。

## Consequences

VS2013 缓存 bootstrapper 缺失时，列表出现一个精确套件恢复行而不是几十条实现组件；缓存完整时仍只露官方 bundle 卸载入口。共享运行库和其他 bundle 仍在使用的产品不会被连坐。现代 VS2017+ 不会误进 legacy MSI 直卸；若 Installer 本体也丢失，产品仍表现为不可恢复而不是假装有安全通用卸载。

## Verification

- `internal/platform/apps_registry_test.go::TestAppRegistrationFacts`（Burn bundle 字段）
- `internal/residuals/apps_suite_test.go::TestVisualStudio2013And2015SuitesStayInSeparateGenerations`
- `internal/residuals/apps_suite_test.go::TestModernVisualStudioDoesNotEnterLegacyMSISuiteRecovery`
- `internal/residuals/apps_suite_test.go::TestVisualStudioGenerationRejectsForeignYearProducts`
- `internal/residuals/apps_suite_test.go::TestBurnDependencyEvidenceBuildsExactSuiteWhenBundleCacheMissing`
- `internal/residuals/apps_suite_test.go::TestHealthyBurnBundleKeepsOfficialUninstallerInsteadOfSuite`
- `internal/residuals/apps_suite_test.go::TestBurnDependencyCoverageHidesOnlyOwnedImplementationMSIs`
- `internal/residuals/apps_suite_test.go::TestBurnDependencyEvidenceMergesAliasesBeforeOwnershipDecision`
- `internal/residuals/apps_suite_test.go::TestBurnBundleIdentityRequiresMachineRegistration`
- `internal/residuals/apps_suite_test.go::TestBurnHostSpecificSQLToolsAreNotSharedRuntime`
- `internal/residuals/apps_suite_test.go::TestSuiteResidualCleanupIgnoresSharedProducts`
- `internal/residuals/apps_suite_test.go::TestSuiteFallbackExcludesSharedRuntime`
- `internal/residuals/apps_suite_test.go::TestBurnInventoryCoverageMergesProviderAliases`
- `internal/residuals/apps_suite_test.go::TestSuiteCleanupRequiresCompleteMSIInventory`
- `internal/platform/msi_windows_test.go::TestMSIPresenceRequiresConfirmedUnknownProduct`

Proved: 制造型红跑撤掉精确 Burn 产品选择后，`TestBurnDependencyEvidenceBuildsExactSuiteWhenBundleCacheMissing` 红成 `suites=0, want exact burn suite`，见 `docs/agent-notes-evidence/2026-11-30-burn-exact-red.log`；恢复后同 focused 集绿，见 `docs/agent-notes-evidence/2026-11-30-burn-exact-green.log`。

Proved: 2026-12-02 修复前，无 Burn fallback 认领共享运行时、多 alias 隐藏共享组件、取消中断的 MSI 枚举被当成家族已卸载、非法产品码被当成已卸载，四条回归测试均失败，见 `docs/agent-notes-evidence/2026-12-02-fortnight-regressions-red.log` 与 `docs/agent-notes-evidence/2026-12-02-fortnight-index-update-red.log`；修复后全部通过。

review 追加红绿证据：三条防护测试先在未修代码上红（alias 误作 core、HKCU 扩权、SQL Compact VS 工具误作 shared），修复后同 focused 集绿，见 `docs/agent-notes-evidence/2026-11-30-burn-review-hardening-red.log` 和 `docs/agent-notes-evidence/2026-11-30-burn-review-hardening-green.log`。

实机证据：VS2015 Update 3 最小化安装后，不改动磁盘、只把缓存存在性探测替换为缺失进行仿真：精确 Burn 套件为 `state=1 evidence=1 products=135 recovery=33 missing=0`，见 `docs/agent-notes-evidence/2026-11-30-burn-vs2015-real-damaged.log`。VS2017/2019/2022/2026 均以 CoreEditor 最小工作负载真实安装，实例元数据在 `_Instances`（channel 15/16/17/18），ARP 均指向现代 Installer `setup.exe uninstall --installPath ...`、没有 `BundleProviderKey`；矩阵扫描只有既有 VS2012 productless residual row，没有任何现代 VS 进入 legacy suite，见 `docs/agent-notes-evidence/2026-11-30-modern-visual-studio-instances-arp.json` 和 `docs/agent-notes-evidence/2026-11-30-visual-studio-matrix-current-suites.log`。安装实验初期一次 VS2026 installPath 引号错误产生了 `C:\Program` 重复实例，这反而证实了现代实例元数据/ARP 才是事实源；正确路径实例已重新安装，畸形实例未手工删文件。

实机证据：VS2013 Update 5 最小化安装完成后，短暂把 `Package Cache\{693b15f4...}\vs_community.exe` 改名模拟缺失；`SuiteApps` 生成 `state=1 evidence=1 products=107 recovery=59 missing=0` 的可恢复套件，扫描后文件已恢复，见 `docs/agent-notes-evidence/2026-11-30-burn-vs2013-real-damaged.log`。VS2022 最小安装的 ARP uninstall 是 `setup.exe uninstall --installPath ...`，MSI 事实层只见共享 Setup WMI/Configuration；未把它们纳入 legacy 套件。
