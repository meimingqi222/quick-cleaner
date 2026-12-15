# Agent Note: 废纸篓 bundle 路径必须喂给残留扫描

Status: implemented

## Problem

卸载浮窗里 HealthMonitor 这类内嵌 helper 的数据目录（`~/Library/HTTPStorages`、
`~/Library/Caches` 下的 `com.vendor.App5.HealthMonitor`）全部落在
「特权与自启后台服务 / 需系统授权」组，全部不预选，清理按钮恒灰，用户
面对一张什么都清理不了的卡片。

根因是 `reportUninstalled` 构造的 `InstalledApp` 丢掉了 `InstallLocation`。
`macAppBundleIDs` 在 `InstallLocation == nil` 时直接短路，只认主 bundle ID；
helper 目录名（`com.macpaw.cleanmymac5.healthmonitor`）既不是主 ID 也不在
封闭 helper 后缀表里，卫星匹配够不着，只剩 `vendorPrefixes` 的厂商前缀
匹配兜底——那一路一律标 `Possible`，而 `DefaultSelection` 只收
`Certain && !RequiresConfirmation`。

## Decision

`reportUninstalled` 把 `platform.TrashedApp.Path` 原样放进
`inst.InstallLocation`。废纸篓里的 .app 本体仍在，
`Contents/Library/LoginItems/*.app`、`.xpc`、`.appex` 的 Info.plist
都可读，于是 helper 的完整 bundle ID 进入卫星匹配：精确 ID 命中是
`Certain`，覆盖同路径的厂商前缀 `Possible`（Dedupe 保留更高置信度），
默认预选，清理按钮可用。

diff 通道（rm / Finder 立即删除）拿到的 `app.Path` 已经不存在，照样填：
所有下游读者对缺失目录都是安全空转（WalkDir 遇错即停、codesign 超时、
messaging 打不开根目录），不会因此误判或扫出新目标。

## Alternatives considered

**把 `.healthmonitor` 这类后缀加进 `helper_id_suffixes`。** 后缀表是封闭
白名单，逐个补永远追不上厂商命名；读 bundle 内的真实 ID 才是权威来源。

**给浮窗的 confirm 组默认预选。** 厂商前缀匹配本就该保守（同厂商另一产品
的数据不能默认勾选），问题出在确定归属的证据没被利用，不是选择策略太严。

## Consequences

拖入废纸篓（trash 通道）的检测现在与「应用页扫残留」得到同样的内嵌
组件证据：helper 数据目录确定归属、默认预选、可一键清理。真正只靠
厂商前缀命中的项（同厂商兄弟产品数据）仍然不预选，保守语义不变。

## Verification

- `internal/app/trash_watch_darwin_test.go::TestUninstallReportFeedsTrashedBundleLocationToScan`
- `internal/residuals/apps_residual_scan_test.go::TestMacResidualScanEmbeddedHelperDirsStayCertain`

Proved: 撤掉 `inst.InstallLocation = &app.Path` 后，focused 测试报
`scan lost the trashed bundle location: … InstallLocation:<nil>` 自然红，
恢复后同 focused 转绿；输出见 `docs/agent-notes-evidence/2026-11-02-trashed-location-red.log`
与 `docs/agent-notes-evidence/2026-11-02-trashed-location-green.log`。
