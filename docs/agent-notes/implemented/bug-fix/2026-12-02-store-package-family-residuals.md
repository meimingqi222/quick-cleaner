# Agent Note: Store 应用残留清理要确认整个包族已卸载

Status: implemented

## Problem

包的完整名称包含版本和体系结构。更新替换了旧版本后，旧名称可能查询不到，但新版本仍使用同一个 Packages 目录。

## Decision

清理前核对完整名称与记录中的包族名，再通过 WinRT 查询原桌面用户在该包族下的登记。只有成功取得空迭代器才确认目录可清理。无法确定用户或查询失败时保留数据。

2026-12-02：`appxFileURIToPath` 直接使用 `url.Parse` 的解码结果，不再二次 `PathUnescape`，并拒绝非本机 UNC host 的 `file://` 图标路径；`ReadWindowsStoreApps`、`WindowsStoreAppPresent` 与 `UninstallWindowsStoreApp` 均以原桌面用户 SID 与当前进程令牌核验身份（`appxNeedsDesktopToken`），令牌不可读或缺失原用户 SID 时拒绝卸载。

## Alternatives considered

按完整名称检查适用于核实指定版本的官方卸载。通过可卸载应用列表反查包族会忽略列表中过滤掉的包，也无法区分查询失败和空结果。

## Consequences

同一包族仍有其他版本时保留残留数据。整个包族都已卸载时可以继续清理。

## Verification

- `internal/app/native_windows_test.go::TestStoreResidualsFollowPackageFamilyAcrossVersions`
- `internal/platform/apps_appx_windows_test.go::TestReadWindowsStoreAppsAndPresence`
- `internal/platform/apps_appx_test.go::TestAppxLogoURIPreservesLiteralEscapes`
- `internal/platform/apps_appx_windows_test.go::TestStoreRemovalRequiresVerifiedUser`

Proved: 修复前，模拟旧版本消失、新版本仍在册时，残留清理获准执行。见 `docs/agent-notes-evidence/2026-12-02-uninstall-and-prune-review-red.log`。

Proved: 2026-12-02 修复前，`file:///C:/Apps/100%2520/Logo.png` 被二次解码成 `100 `，且不可读令牌仍获准按当前用户卸载，见 `docs/agent-notes-evidence/2026-12-02-fortnight-regressions-red.log` 与 `docs/agent-notes-evidence/2026-12-02-fortnight-ownership-red.log`；修复后均通过。
