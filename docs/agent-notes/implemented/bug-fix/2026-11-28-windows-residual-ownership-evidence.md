# Agent Note: Windows 残留弱证据不能靠子串认归属

Status: implemented

## Problem

Factory Desktop 0.208.0（Squirrel 安装）卸载后的残留复核把一批别的软件列成
「可能」残留：`MicrosoftEdgeUpdateTaskMachineCore/UA`、`CCleaner Update`、
`Opera scheduled Autoupdate ...`，以及 `C:\Program Files (x86)\FormatFactory`。

两条独立的弱证据叠加造成了误归属：

1. Factory 的官方卸载命令指向安装目录里的 `Update.exe`。扫描器把这个 basename
   收进应用证据后，对计划任务 XML 做纯子串匹配；`MicrosoftEdgeUpdate.exe`、
   `CCUpdate.exe`、`opera_autoupdate.exe` 都包含连续的 `update.exe`，于是这些
   其他厂商的更新任务被当成 Factory 残留。
2. Windows 残留扫描有意把 Program Files 根列入数据根，用来发现安装在系统程序目录的
   应用残留。模糊名称匹配先把大小写/分隔符合并掉，再做包含匹配；单词应用名
   `Factory` 是 `FormatFactory` 的后缀，于是一个 concatenated brand 被当成同一个应用。

这些行虽然只是「可能」、默认不勾选，但「全选」会把错误的系统/浏览器/其他软件
更新任务和应用目录放进同一批评审，归属证据本身必须更严格。

## Decision

- 可执行文件名证据必须命中完整 basename 边界。`fixture.exe` 可以匹配
  `C:\Apps\fixture.exe --run`，不能匹配 `myfixture.exe`、`fixture.exe.config`、
  `MicrosoftEdgeUpdate.exe` 或 `CCUpdate.exe`。
- `update.exe`、`setup.exe`、`unins000.exe` 这类通用安装/更新程序名进入
  `rules/residual-windows.toml` 的 `generic_executable_names`，不再单独作为弱归属证据。
  安装目录路径仍是确定证据，因此真正指向 `%LOCALAPPDATA%\Factory\Update.exe` 的任务
  仍会按 install-path evidence 命中。
- 单词应用名的正向包含匹配必须有分隔词边界：`Factory` 仍匹配
  `The San Francisco AI Factory, Inc` 和 `Factory Beta`，不再匹配 concatenated 的
  `FormatFactory`。带版本号的反向短名比例规则（P81）保持不变。
- `residual-windows` 规则版本升到 6，通用 executable 名作为共享事实留在规则里。

## Alternatives considered

- **只保留安装目录证据，删除所有 Possible 名称/EXE 匹配。** 拒绝：会漏掉真实的
  开始菜单目录、按产品名命名的数据目录和不重复安装路径的残留；问题不是 Possible
  置信度本身，而是弱证据把 substring 当 ownership。
- **只硬编码排除 `update.exe`。** 拒绝：setup/uninstall/unins* 是同一类通用安装器名；
  这类共享事实本来就在 `residual-windows` 规则维护，硬编码会分叉。
- **把计划任务 XML 完整解析成命令行 argv。** 暂不需要：任务 XML 里的命令可含环境变量、
  引号和参数，当前防护只需要避免 basename 子串误命中；安装路径证据继续走路径包含。
- **要求单词名必须同时匹配 publisher。** 拒绝：不少登记项 publisher 为空或不规范，
  会把真实的 `Factory Beta` / 开始菜单目录一并漏掉。分隔词边界已经去掉本次的
  concatenated-brand false positive。

## Consequences

- Factory 官方卸载后不再关联 Edge/CCleaner/Opera 的更新任务，也不会把
  FormatFactory 当疑似应用数据目录。
- `The San Francisco AI Factory, Inc` 开始菜单目录仍会列出；这不是误报，而是
  Factory 卸载后真实留下的空目录（本机实测 0 B）。它仍是 Possible 且默认不勾选。
- 通用 `update.exe` 的 Prefetch、崩溃转储、App Paths、启动项等也不再能单独证明归属；
  如果命令或值同时包含安装目录，仍会作为确定证据出现。

## Verification

- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualSingleWordNameNeedsTokenBoundary`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualExeEvidenceRequiresExactNonGenericBasename`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualFactoryDoesNotClaimFormatFactoryOrUpdaterTasks`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualScanAndPostUninstallVerification`

Proved: 制造型红跑分别只撤一处防护。恢复通用 executable 弱证据后，
`Rogue Update` 计划任务被误报，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-red-generic-exe.log`；
把 executable 判定退回纯子串后，`myfixture.exe`、`fixture.exe.config`、Edge/CCleaner/Opera
更新器全部误命中，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-red-exe-boundary.log`；
把单词名退回纯子串后，`FormatFactory` 被误报为疑似应用数据目录，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-red-name-boundary.log`。
恢复后同一组 focused 测试全绿，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-green.log`。

实机复现：下载 Factory Desktop 0.208.0 官方安装包（SHA256
`7aac448db92b855c328fa975729593053be51cd94829b58754a1c5003dda5d9c`），silent install 后扫描，
结果只有安装目录、桌面快捷方式、卸载登记项和 Factory 开始菜单目录，没有 Edge 更新任务，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-realscan-before-uninstall.log`；
执行官方 `Update.exe --uninstall` 后再扫，只剩 Factory 安装目录残骸和真实的开始菜单空目录，证据
`docs/agent-notes-evidence/2026-11-28-windows-residual-ownership-realscan-after-uninstall.log`。

Pitfalls checked: P31/P32 的身份证据边界不回退；P37 的逐项身份复核未改；P49 的
完整登记别名与官方卸载语义未改；P81 的短名反向比例未放宽；P84/P91 的残留清理授权和
复核流程未改；P140 的安装路径边界与共享注册表键防护保留。新增 P141 防止把 basename
或单词 substring 重新当成归属证据。
