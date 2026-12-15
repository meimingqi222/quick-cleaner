# Agent Note: Windows 残留注册表锚点不能在 TOML 单引号里写双反斜杠

Status: implemented

## Problem

在 Windows 卸载 Microsoft Store 应用 `OpenAI.Codex`（显示名 `ChatGPT`）后的实机残留复核中，COM 组件残留被扫描输出为：

```
HKCU\Software\\Classes\CLSID\{D8D44CAC-24B2-4209-9F12-538D508BBE2B}
```

路径中间包含双反斜杠 `\\`。根因在 `rules/residual-windows.toml` 的 `app_compat_keys`、`shell_extension_parents`、`shell_extension_approved_keys`、`com_classes_roots` 四项使用了 TOML 单引号字面量字符串（`'...'`，不解析转义）却写了 `\\`（如 `'SOFTWARE\\Classes'`）。

Windows 注册表读接口容忍连续反斜杠，因此扫描阶段能正常命中并向用户展示；但清理阶段的注册表路径守卫 `internal/platform/apps_residual_clean_windows_policy.go`（`residualCleanRegistryPath`）会拒绝任意空路径段（`part == ""`），导致所有 COM 组件、Shell 扩展和 AppCompat 残留项在真正点击清理时全部被拒绝失败。既有测试 `TestWindowsResidualCOMOwnershipAndShellLinks` 直接读取同一份规则列表来构造 fixture 键，因此没有暴露该不变量冲突。

## Decision

1. 修复 `rules/residual-windows.toml` 中上述 4 个锚点列表为标准单反斜杠路径（与同文件 `run_keys`、`service_keys`、`mui_cache_keys` 保持一致）。
2. 不放宽 `residualCleanRegistryPath` 对空段的拒绝守卫：异常路径必须在规则和发现层拦截，而不是削弱删除前校验。
3. 在 `internal/residuals/apps_residual_windows_policy_test.go` 新增 `TestWindowsResidualRegistryAnchorsHaveCleanPathSegments` 锁定 `residual-windows` 全部注册表锚点路径不得含空段、`\\`、`.`/`..` 或首尾反斜杠，并在 `TestWindowsResidualCOMOwnershipAndShellLinks` 断言产出的残留路径不含 `\\`。
4. 同步为 Store 应用在 `internal/residuals/apps_residual_windows_files.go` 补充 `storeAppPackageNameHints`：当应用显示名（如 `ChatGPT`）与 MSIX 包名（如 `OpenAI.Codex`）不同时，仅对通过安全词校验的精确 `<product>` / `<vendor>\<product>` 目录输出 `ResidualLikelyAppDataDir`（`Possible`，不默认勾选），绝不越权预选或碰 `%USERPROFILE%\.codex` 等用户目录。

## Alternatives considered

- 在 `residualCleanRegistryPath` 里折叠连续反斜杠或改由 `clean` 层归一化路径：会掩盖规则格式错误，且破坏扫描记录路径与清理校验路径的一致性。
- 在 `apps_residual_windows_registry.go` 消费端临时 `strings.ReplaceAll(base, "\\\\", "\\")`：治标不治本，规则文件里仍保留错误的字面量路径。

## Consequences

- COM 组件（CLSID / TypeLib / ProgID）、Shell 扩展和 AppCompat 注册表残留产出的路径与清理守卫完全一致，可正常通过校验并清理。
- 未来向 `rules/residual-windows.toml` 新增任何注册表锚点列表项时，若误在 TOML 单引号内双写反斜杠，测试会立即报错拦截。
- Store 应用在显示名与包名不一致时，对应的非沙盒数据目录会以「可能」置信度展示供用户手动确认，保持零误删边界。

## Verification

- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualRegistryAnchorsHaveCleanPathSegments`
- `internal/residuals/apps_residual_windows_policy_test.go::TestWindowsResidualCOMOwnershipAndShellLinks`
- `internal/residuals/apps_uninstall_appx_test.go::TestStoreAppResidualPackageNameHintsArePossibleOnly`

Proved: natural red (TDD) — running `go test -v ./internal/core -run "TestWindowsResidualCOMOwnershipAndShellLinks|TestWindowsResidualRegistryAnchorsHaveCleanPathSegments|TestStoreAppResidualPackageNameHintsArePossibleOnly"` before the fix failed all three tests (`emitted registry path contains double backslash that cleaner rejects: "SOFTWARE\\\\Classes\\CLSID\\{12345678-1234-1234-1234-1234567890AB}"`, `empty or dot registry path segment in app_compat_keys`, and missing Store package-name hints), logged in `docs/agent-notes-evidence/2026-12-01-windows-residual-anchor-double-backslash-red.log`. After fixing `rules/residual-windows.toml` and adding `storeAppPackageNameHints`, the identical focused test command passed cleanly, logged in `docs/agent-notes-evidence/2026-12-01-windows-residual-anchor-double-backslash-green.log`.
