# Agent Note: 已证死亡的 MSI 产品可以剥离登记，但只能由类型化死亡证据开门

Status: implemented

## Problem

2026-11-30 真机卫星卸载中，`WCF Data Services Tools for Microsoft Visual Studio 2012` 的官方卸载通道证实死亡：第一次 1706（索要早已消失的 Burn 原源 `WcfDataServicesDev11Tools.msi`），手工 verbose 复现第二次 1725/2265（InstallFinalize 存储提交失败），两次死法不同说明产品已处于半卸载损坏中间态。宿主已死、原源已失、安装半毁——这类 VS2012 时代组件连微软自己的 `Setup.ForcedUninstall.exe` 都修不动。若无出路，这些产品连同安装树里的文件就是用户最反对的「永久残留」；但若简单地用删文件/删登记兜底，又违背了套件设计的核心原则。

同时暴露出执行器缺陷：卫星按字母序执行，一个死卫星挡在前面，后面健康的卫星（如 SQL Compact 工具）永远没有执行机会。

## Decision

**登记剥离层**（`internal/residuals/apps_suite_strip.go`），三重门禁缺一不可：

1. **类型化死亡证据**：`SuiteStepError`/`SuiteStepIncompleteError` 失败时由执行器/应用层写入 `dead-products.jsonl`；无证据的产品（包括手工想清的）一律拒绝。
2. **存活 profile 认领复核**：剥离时用实时产品事实重新跑 `suiteProfileClaims`——防跨代误伤（测试用真机 VS2022 的 Entity Framework Tools 反例锁定）。
3. **产品仍在册**：已消失的自然成功退出。

剥离范围精确到产品自身：`UserData\S-1-5-18\Products\<packed>` 整树 + 两个位宽的 ARP 键。**绝不碰 Components 反向引用**（与其他产品共享，误删会破坏健康安装）、绝不删文件（文件成为普通残留，归既有残留扫描流程）。打包算法（字段 1-3 字符反转、字段 4-5 字节内 nibbles 交换）以真机 UserData 键名为 ground truth 锁定。执行后必须验证枚举遗忘产品，不信删除动作本身。

**执行器卫星语义修正**（`apps_suite_uninstall.go`）：卫星是相互独立的产品——卫星失败记录证据后继续，核心失败仍然即停（链式相互依赖）；已有死亡证据的产品在后续恢复尝试中直接跳过（官方路径救不活它，重试只是浪费几分钟再失败一次，剥离层才是出口）。

**UI**：套件行菜单「清除已死亡组件的卸载登记…」仅在有死亡证据时可用；确认对话框逐产品列出并明确说明「只删登记不删文件、不可撤销」；执行后刷新列表，套件自然进入残留待清理状态。

2026-12-02：用户取消（1602）或安装器正忙（1618）时停止整个序列，保留官方重试机会。读取旧证据时也排除这两种退出码。剥离时先删除并核实两个 ARP 视图，最后处理保存产品身份的 Installer 键。中途出错仍可重新验证产品归属。如果旧版本已删掉身份键，只在全部登记都确认消失后返回成功。`DeadSuiteProducts` 列出候选前同样重新读取实时 MSI 产品事实、按大小写无关去重产品码、用 `suiteProfileClaims` 复核归属，并使用实时产品名。

## Alternatives considered

- 诊断并修复 1725 根因（重启后重试）：1725 是提交层通用失败，两次失败模式不同说明损坏是结构性的；且用户已明确选择登记剥离路线。
- 连 Components 反引一起清（msizap 全集）：组件与其他产品共享，风险不可控，残留的组件引用无害（惰性）。
- 失败即停语义不变：实测字母序死卫星会永久阻断后面健康卫星，独立性假设对卫星不成立；核心链保持即停。
-  consent 复用现有确认框而非新建对话框类型：`askConfirm` 已支持任意文案与确认回调，逐产品列名即满足知情同意。

## Consequences

死亡产品的闭环：官方卸载失败 → 证据记录 → 健康卫星不再被阻断、死亡卫星不再白试 → 用户知情同意后剥离登记 → 套件进入残留待清理 → 文件走残留扫描。红跑实践还抓到一处测试质量 bug：无证据测试原用非法产品码 `{NODEATH}`，会在打包门禁因错误原因通过（假绿），已修正为合法格式——证明制造型红跑不是形式主义。

代价：证据存储是新的状态文件（jsonl，附加写）；剥离本身不可逆，靠三重门禁与逐产品知情同意控制风险。

## Verification

- `internal/residuals/apps_suite_strip_test.go::TestMSITransientExitAllowsRetry`
- `internal/residuals/apps_suite_strip_test.go::TestStripDeadMSIRetryCompletesAllKeys`
- `internal/residuals/apps_suite_strip_test.go::TestStripDeadMSIRequiresConfirmedAbsenceWithoutProductFacts`
- `internal/residuals/apps_suite_strip_test.go::TestDeadMSIListingRequiresCurrentOwnership`

Proved: 修复前两种暂态退出都继续运行了核心组件，产生可剥离证据。模拟 ARP 删除失败后，第二次调用只删除了三个键中的一个就返回成功。 见 `docs/agent-notes-evidence/2026-12-02-uninstall-and-prune-review-red.log`。

Proved: 2026-12-02 修复前，`deadSuiteProducts` 未按大小写去重、未复核实时套件归属并保留陈旧产品名，返回 3 行，见 `docs/agent-notes-evidence/2026-12-02-fortnight-ownership-red.log`；修复后仅返回 1 行实时归属产品。

- `internal/residuals/apps_suite_strip_test.go::TestMSIPackedProductCodeMatchesInstallerGroundTruth`
- `internal/residuals/apps_suite_strip_test.go::TestStripDeadMSIProductRefusesWithoutDeathEvidence`
- `internal/residuals/apps_suite_strip_test.go::TestStripDeadMSIProductRemovesRegistrationAndVerifies`
- `internal/residuals/apps_suite_strip_test.go::TestStripDeadMSIProductRevalidatesProfileClaim`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoverySatelliteFailureRecordsEvidenceAndContinues`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoverySkipsProductsWithDeathEvidence`
- `internal/residuals/apps_suite_test.go::TestSuiteRecoveryCoreFailureStillStopsEverything`

真机端到端（2026-11-30）：WCF 工具剥离后 `MsiEnumProducts` 遗忘（installed=false）；WCF 语言包剥离 err=nil（HKLM64 ARP 缺失被正确容忍——由此补了 notFound 容错 seam 与 `TestStripDeadMSIProductToleratesAlreadyAbsentKeys`/`RealDeletionErrorsAreFatal` 两条测试）；SQL Compact 工具经核验 MSI 路径正常卸除（证明健康卫星给定机会就能走官方通道）；终态套件 state=3、安装树置信度回升 Certain（所有权闸门正确放开）、1267 项残留待清。

Proved: 制造型红跑三份——撤卫星继续 `docs/agent-notes-evidence/2026-11-30-suite-satellite-continue-red.log`（健康卫星被阻断）、撤死亡跳过 `docs/agent-notes-evidence/2026-11-30-suite-dead-skip-red.log`（死亡产品被重试）、绕证据门禁 `docs/agent-notes-evidence/2026-11-30-strip-evidence-gate-red.log`（无证据剥离放行 err=nil）；恢复后同 focused 全绿 `docs/agent-notes-evidence/2026-11-30-suite-satellite-green.log`。打包算法的 ground truth 取自真机 `UserData\S-1-5-18\Products` 实际键名。
