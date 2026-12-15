# Agent Note: macOS 运行时缓存与系统服务必须按真实所有者归因

Status: implemented

## Problem

macOS 孤儿残留巡检把 Java 运行时缓存、Biome 工具缓存、带特权 helper 的第三方服务文件、CLI 守护进程的 LaunchAgent 以及异名数据目录的活应用列成待核对残留，但五类对象的真实状态不同：

1. `Caches/net.java.openjdk.java` 不是应用包，而是微软 OpenJDK 的 `bin/java` 可执行文件代码签名身份。测试场景中已安装多个 JDK，缓存仍会被运行时重建。
2. `Caches/dev.biomejs.biome` 是 Biome 守护进程的日志/socket 目录，由项目依赖或编辑器扩展创建，不是 `.app` 残留。
3. 第三方应用本体已卸载，但它的 LaunchDaemon plist 与关联的 PrivilegedHelperTools bundle 仍在，系统服务仍在运行。原扫描只列了用户目录里的 0 B 工作目录，没有把真正的服务残留作为一个可停止、可验证的清理目标。
4. 用户级 `~/Library/LaunchAgents/*.plist` 中存在非 `.app` 的 CLI 守护进程或服务（如 `com.bwgate.daemon.plist` 指向 `~/.local/bin/bwgate`），原孤儿扫描只拿文件名反 DNS 匹配 `.app` 清单，不验证 plist 指向的可执行文件是否仍然存在，导致活服务被误判为孤儿。
5. 部分已安装应用（尤其是 Tauri/原生应用，如 `OrcaTerm.app` 的 `CFBundleIdentifier` 为 `com.orcaterm.app`）在运行时写入异名的反 DNS 数据目录（`com.orcaterm-desktop.app`），该标识仅嵌入在应用本体二进制或内部元数据中，不在顶层 `Info.plist` 或 Spotlight 索引里，原孤儿扫描因此将活应用的数据目录误判为孤儿。

根因：

- 已安装清单只来自 Spotlight/LaunchServices 的 `.app` bundle，JDK、CLI 工具以及应用二进制内嵌的异名运行标识都不在其中。
- 孤儿扫描没有系统 LaunchDaemon 类型；`AssociatedBundleIdentifiers` 没有被读取，服务文件只能被厂商前缀当成普通文件/目录，无法保证先 `launchctl bootout`；用户级 `LaunchAgents` 同样仅凭文件名归因，未检查 `Program`/`ProgramArguments` 可执行目标是否仍存在。
- `NeedsResidualElevation` 只看父目录可写。root 拥有的 `~/Library/Application Support/<id>` 位于用户可写父目录下，但目录本身不可写，界面不会标“需系统授权”。
- Homebrew cask 只要存在任何 `variations` 就拒绝 brew 卸载。Clash Verge Rev 的 cask 用 variations 选择架构下载地址，因此 QuickCleaner 会跳过官方 cask 卸载并回退到废纸篓，留下服务。
- `residualLabelOwnedBy` 只把 label 转小写，没有把 owner 转小写；混合大小写的 Bundle ID 会被错误拒绝。

## Decision

- **运行时身份进入已安装集合。** `platform.MacRuntimeBundleIDs` 从标准 JDK 根读取 `bin/java` 的 `codesign -d` Identifier，加入孤儿扫描的已安装 ID。只接受真实可执行文件和合法 Bundle ID；失败不影响扫描，也不把未知身份当成删除证据。
- **工具/运行时命名空间按前缀声明，覆盖所有根目录。** `rules/residual-macos.toml` 的 `tool_namespace_prefixes`（`net.java.openjdk`、`com.jetbrains.jbr`、`dev.biomejs`）由 `internal/residuals/apps_orphans.go` 的 `toolNamespaceID` 判定，孤儿扫描与 `internal/residuals/apps_residual_services_macos.go` 的系统服务扫描共用：这些 ID 在 Caches/Logs/WebKit/Preferences 等任意 `orphan_root` 下都不再成为「已卸载应用」候选。不拿 `shared_vendor_prefixes` 当排除表——`com.google`、`com.jetbrains` 名下还有真实产品，那会把它们的残留一起压掉。
- **系统服务成为独立残留类型。** 新增 `ResidualLaunchService`，读取 LaunchDaemon plist 的 `Label`、`ProgramArguments`/`Program` 和唯一 `AssociatedBundleIdentifiers`。只有 label 是 owner 的组件、helper 位于 `/Library/PrivilegedHelperTools/<component>.bundle` 且 component 也属于同一 owner 时才收。一个服务只产生一个条目，代替原来松散的 plist + helper 两个普通文件项。
- **服务清理先停服务再删文件。** `RemovePrivilegedLaunchService` 在提权脚本中先检查 `system/<label>` 是否加载，加载时执行 `launchctl bootout system/<label>`；bootout 失败就停止，不删 plist/helper。完成后必须同时确认 plist 与 helper 都消失。扫描时冻结 plist 和 helper 的 dev/ino 身份，清理前重新读取 plist 并复核 label、owner、helper 路径。
- **应用扫描也产出服务项。** 按应用扫描用该应用的 Bundle ID 集合匹配服务，而不是依赖厂商前缀；孤儿扫描只在 owner 已不存在时收服务。
- **提权判定覆盖只读目录。** `NeedsResidualElevation` 在父目录可写后继续检查目标目录自身是否可写；root 拥有的目录因此会正确显示“需系统授权”。
- **Cask variations 只允许下载元数据变化。** `caskVariationsKeepArtifacts` 允许 `url`/`sha256`/`version` 等不改变 artifacts 的字段；任何 `artifacts`、`uninstall`、`zap` 或未知字段仍使 `AppOnly` 为 false，继续拒绝自动卸载。
- **label 归属比较大小写无关。** `residualLabelOwnedBy` 同时规范化 label 和 id，保留组件边界，不做子串匹配。
- **用户级 `LaunchAgents` 必须解析 plist 证明可执行目标已消失。** `internal/residuals/apps_orphans.go` 的 `orphanLaunchAgentOwner` 在准入 `~/Library/LaunchAgents/*.plist` 前读取 plist（`Program`/`ProgramArguments[0]`、`BundleProgram`、`Label`、兼容单字符串与数组格式的 `AssociatedBundleIdentifiers`）：任一关联身份存活，或绝对路径可执行文件在废纸篓之外真实存在时，一律不判孤儿；无法读取/解析、相对路径、空桩 plist 或指向未挂载 `/Volumes/<vol>` 时 fail-closed。清理前门禁 `OrphanOwnersAllGone` 通过 `orphanOwnersGoneWith` 复核 `LaunchAgent` 的可执行文件仍不存在。
- **异名数据目录由候选驱动的已安装应用嵌入式归属验证排除。** `internal/platform/apps_orphans_embedded.go` 的 `SupplementEmbeddedBundleOwners` 仅在扫描收拢到少量候选孤儿 ID 后执行：先以非通用产品词做零 I/O 预筛，仅对命中产品词的真实已安装 `.app`（经 `macInstalledLocation` 排除废纸篓、缓存备份与挂载 DMG）流式检索元数据（`Info.plist`、嵌套 helper `Info.plist`、`package.json`）与主可执行文件；只有找到完整反 DNS 标识字面量才将该 ID 记入已安装集合，且扫描与 `OrphanOwnersAllGone` 复核共用此步骤。

## Alternatives considered

- 只把三个 ID 加入黑名单：能消掉当前截图，但下一个 JDK、CLI 工具或系统服务还会重复。拒绝。
- 把服务当作“应用仍安装”的证据：会压掉 Clash 服务残留，使用户永远无法清理。拒绝；服务只在显式关联且应用本体消失时进入孤儿候选。
- 只删 helper bundle，不 bootout：运行中的服务会继续持有或重建文件，清理结果不可信。拒绝。
- 把服务拆成 plist 和 helper 两个普通项：用户只选 helper 时服务仍在运行，且无法原子验证。拒绝。
- 因 variations 存在就一律拒绝 cask：Clash 等正常 cask 会被迫回退到废纸篓，正是服务残留的来源。改为只拒绝会改变 artifacts/uninstall 范围的 variation。
- 仅靠规则逐个写异名应用别名（如只写死 `OrcaTerm`）或只靠产品词模糊匹配压掉候选：前者换一款 Tauri/原生应用就会复发，后者容易误压同产品词的真孤儿。改为产品词预筛 + 活应用包内完整反 DNS 标识字面量验证。

## Consequences

- 扫描现在产出一个系统服务项，而不是只显示 0 B 的用户目录；服务项必须手动勾选并触发管理员授权。
- Java 与 Biome 的两类缓存不再进入孤儿列表；部分带 CloudKit 数据的应用仍只在有 Full Disk Access 时可见，且保持手工确认。
- 服务项清理失败会保留原条目，不会把部分删除报成成功。
- 旧式或自定义路径的第三方 daemon 如果没有唯一 `AssociatedBundleIdentifiers`，仍不会被自动认领；这是有意的 false-negative。
- Cask variations 放宽只覆盖不改变卸载范围的平台/下载差异；Ruby 定义、第三方 tap、多 app、flight block 等原有拒绝条件不变。
- 用户级 `LaunchAgents` 对 shell 包装器（`/bin/sh`、`/usr/bin/open`）、相对路径、空桩 plist、未挂载外接卷以及指向尚未清理的 `~/Library/Application Support` 残留 helper 的 plist 保持 fail-closed；这是有意的 false-negative，防止误停活 CLI 服务。
- 嵌入式标识验证为兼容 Rust/Tauri 无空字节分隔的紧凑 `.rodata` 字符串，不做前后非字母边界限制；若本机同时存在共享产品词的活应用且其包内包含已卸载应用的完整反 DNS ID 子串（或旧版迁移代码引用），会产生有限的 false-negative，但绝不会误删活应用数据。

## Verification

- `internal/residuals/apps_residual_services_test.go::TestMacLaunchServiceScanUsesExactAssociatedBundle`
- `internal/residuals/apps_residual_services_test.go::TestMacLaunchServiceScanRejectsLooseOrMismatchedEvidence`
- `internal/residuals/apps_residual_services_test.go::TestMacLaunchServiceCleanupRechecksFrozenEvidence`
- `internal/residuals/apps_residual_scan_test.go::TestMacAppResidualScanFindsOwnedLaunchServiceAsOneItem`
- `internal/residuals/apps_residual_clean_test.go::TestResidualLabelOwnedByComponentBoundary`
- `internal/platform/residual_launch_service_test.go::TestResidualLaunchServiceRemovalUsesLabelAndVerifiesBothPaths`
- `internal/platform/residual_launch_service_test.go::TestResidualLaunchServiceRemovalRejectsUnreviewedPaths`
- `internal/platform/apps_runtime_darwin_test.go::TestMacRuntimeBundleIDsUsesExecutableIdentity`
- `internal/platform/apps_runtime_darwin_test.go::TestParseCodesignIdentifier`
- `internal/platform/residual_elevation_test.go::TestNeedsResidualElevationIncludesReadOnlyDirectoryUnderWritableParent`
- `internal/residuals/cask_test.go::TestInstalledCaskScopeRefusesUnknownAndIncidentalRemoval`
- `internal/residuals/apps_cask_uninstall_test.go::TestAppCaskUninstallerReceiptBoundContract`
- `internal/residuals/apps_orphans_test.go::TestOrphanResidualScanKeepsLiveFamiliesAndRejectsFilenameNoise`
- `internal/residuals/apps_orphans_namespace_test.go::TestOrphanScanExcludesDeclaredToolNamespacesInEveryRoot`
- `internal/residuals/apps_orphans_namespace_test.go::TestOrphanLaunchServiceSkipsToolNamespaceOwner`
- `internal/residuals/apps_orphans_launch_agent_test.go::TestOrphanLaunchAgentRequiresMissingExecutable`
- `internal/platform/apps_orphans_embedded_test.go::TestMacSupplementEmbeddedOwnersFindsMismatchedBundleID`
- `internal/platform/apps_orphans_embedded_test.go::TestMacCollectInstalledBundlesExcludesTrashCachesAndDiskImages`

Proved: manufactured red — removing the helper-component owner guard made the `helper_outside_owner` subtest accept `com.example.Other.bundle`; restored guard and the identical focused test passed. Logs: `docs/agent-notes-evidence/2026-12-08-macos-service-ownership-red.log` and `docs/agent-notes-evidence/2026-12-08-macos-service-ownership-green.log`.

Proved: manufactured red — removing the runtime/tool exclusions made the orphan test return the Java runtime cache twice and the Biome cache; restored declarations and the identical focused test passed. Logs: `docs/agent-notes-evidence/2026-12-08-macos-runtime-cache-red.log` and `docs/agent-notes-evidence/2026-12-08-macos-runtime-cache-green.log`.

Proved: TDD red — before `tool_namespace_prefixes`/`toolNamespaceID` existed, the focused namespace tests listed the Java launcher cache under Caches, WebKit and Preferences, the JBR cache, the Biome Saved Application State entry and a tool-namespace LaunchDaemon; after the predicate the same focused tests pass while Caches/com.google.Chrome, Caches/com.jetbrains.intellij and an undeclared Caches/dev.other.tool stay reportable. Logs: `docs/agent-notes-evidence/2026-12-08-orphan-tool-namespace-red.log` and `docs/agent-notes-evidence/2026-12-08-orphan-tool-namespace-green.log`.

Proved: manufactured red — restoring the old “any variations map is unsafe” behavior made the empty variation case fail `TestInstalledCaskScopeRefusesUnknownAndIncidentalRemoval`; restored artifact-only variation policy and the identical focused test passed. Logs: `docs/agent-notes-evidence/2026-12-08-macos-cask-variation-red.log` and `docs/agent-notes-evidence/2026-12-08-macos-cask-variation-green.log`.

Fixture-based verification returned one `ResidualLaunchService` with a privileged helper and no Java/Biome candidates. No cleanup was executed.
