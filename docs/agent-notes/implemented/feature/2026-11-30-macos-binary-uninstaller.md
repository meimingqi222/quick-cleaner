# Agent Note: macOS 官方签名二进制卸载器与外接卷基线隔离

Status: implemented

## Problem

1. Docker Desktop（`com.docker.docker`）在 macOS 包内自带官方签名的独立卸载二进制 `/Applications/Docker.app/Contents/MacOS/uninstall`（Team ID `9BNSXJN65R`），但此前 macOS 卸载路由仅支持固定 SHA256 的 `sh`/`bash` 脚本与 `.app` 形态内置卸载器，因此将 `com.docker.docker` 放进了 `manual_uninstall_bundle_ids`；用户在卸载工具中点击「卸载」却被直接拒绝并要求手动去应用设置中卸载。
2. 对确实只能手动卸载的应用，列表按钮仍显示普通「卸载」，点击后只给一句笼统短提示，没有提前区分或展示完整引导。
3. 挂有外接盘的 macOS 机器上，`externalVolumeTrashTargets` 直接硬编码读取 `/Volumes`，导致隔离夹具测试 `TestFilesystemProvidersMatchUnchangedLibraryClaimsBaseline` 收进真实宿主机外接卷废纸篓而失败。

## Decision

- **规则与执行器**：在 `rules/residual-macos.toml` 新增 `[[binary_uninstallers]]` 声明（包含 `bundle_id`、`binary`、`team_id`、`arguments`、`elevated`、`preserves_user_data`、`trash_bundle_after`），通过 `internal/rules/rule_validation.go` 校验路径受限在 `Contents/`、10 位大写字母数字 Apple Team ID 且不与 `manual_uninstall_bundle_ids` / `script_uninstallers` 冲突。
- **Docker 接入**：将 `com.docker.docker` 从 `manual_uninstall_bundle_ids` 移入 `[[binary_uninstallers]]`（`Contents/MacOS/uninstall`、`team_id = "9BNSXJN65R"`、`elevated = false`、`preserves_user_data = false`、`trash_bundle_after = true`）。Docker 官方 `uninstall` 自身内置按需提权（`sudo.WithAdministratorPrivileges`），外层包 `osascript with administrator privileges` 会丢掉父进程的 Full Disk Access TCC 权限导致清理 `~/Library/Containers/com.docker.docker/.com.apple.containermanagerd.metadata.plist` 时触发 `EPERM`，因此必须作为当前用户直接子进程运行。执行前校验 `.app` 与二进制均非符号链接且路径受限、核验 `Info.plist` Bundle ID，并对 `.app` 与二进制执行 `codesign --verify --strict` 及 `TeamIdentifier` 严格比对；执行时保留原用户 `HOME`。任何校验失败、执行失败或取消均不回退裸删；仅在官方卸载成功退出后移除残留 `.app` 外壳并核验 NotFound。因 `preserves_user_data = false`，确认弹窗事前提示数据删除风险。
- **手动卸载引导**：对仍在 `manual_uninstall_bundle_ids` 的应用，列表按钮与右键菜单改显「卸载指引 / Guide」，点击后复用 `AppsPageApp.UninstallGuidance` 展示完整官方指引，保持不自动启动应用、不直接删除本体的约束。
- **外接卷隔离**：`UserRuleRoots` 在 macOS 上显式提供 `volumes: "/Volumes"`，`externalVolumeTrashTargets` 按 `roots["volumes"]` 读取，空值不探测宿主机 `/Volumes`。

2026-12-02：官方卸载器运行期间保留原包目录的文件描述符；执行完成后对该路径重新 Lstat，只有对象相同才送入废纸篓。描述符防止 inode 被重新使用。卸载器可改变目录内容或自行移除应用包。

## Alternatives considered

**对 Docker 二进制使用 `[[script_uninstallers]]` 固定 SHA256。** Docker Desktop 每次发版二进制哈希都会变化，硬编码 SHA256 会导致每个新版本都失效；Apple 代码签名严格验签加 `TeamIdentifier` 锚定才是针对原生 Mach-O 卸载器的稳定信任根。

**直接把 `Docker.app` 移入废纸篓。** Docker Desktop 注册了 `/Library/LaunchDaemons/com.docker.*` 和 `/Library/PrivilegedHelperTools/com.docker.*`，跳过官方卸载器会遗留 root 守护进程与僵尸服务。

## Consequences

用户现在可以直接在 QuickCleaner 中一键调用 Docker Desktop 官方卸载器完成卸载并进入残留复核；真正只能手动卸载的应用在列表中提前标注为「卸载指引」并给出完整指引；挂有外接盘的 macOS 环境也能稳定通过 `go test -race ./...`。

## Verification

- `internal/residuals/apps_binary_uninstall_test.go::TestReviewedUninstallTrashesOnlyOriginalBundle`

Proved: 两个临时目录模拟原包和同名替换包。修复前清理回调收到替换目录并返回成功。 见 `docs/agent-notes-evidence/2026-12-02-uninstall-and-prune-review-red.log`。

- `internal/residuals/apps_binary_uninstall_test.go::TestDockerBinaryUninstallerPolicyAndDataWarning`
- `internal/residuals/apps_binary_uninstall_test.go::TestReviewedBinaryUninstallerVerifiesSignatureAndTrashesAfterSuccess`
- `internal/residuals/apps_binary_uninstall_test.go::TestReviewedBinaryUninstallerPreflightMatchesRealApplicationsBundle`
- `internal/residuals/apps_binary_uninstall_test.go::TestRuleValidationRejectsBadBinaryUninstaller`
- `internal/core/scan_providers_macos_test.go::TestExternalVolumeTrashTargetsFollowVolumesRoot`
- `internal/ui/apps_page_test.go::TestAppsPageManualUninstallShowsGuideButton`

Proved: manufactured red — 临时撤掉 `runReviewedBinaryIn` 中的签名校验调用后，`TestReviewedBinaryUninstallerVerifiesSignatureAndTrashesAfterSuccess` 在 `success-trashes-remaining-bundle`（`verified=false`）和 `signature-failure-refuses-execution-and-trash` 两条子用例均失败；恢复后同 focused 全部转绿。证据见 `docs/agent-notes-evidence/2026-11-30-macos-binary-uninstaller-red.log` 与 `docs/agent-notes-evidence/2026-11-30-macos-binary-uninstaller-green.log`。本机实测 `/usr/bin/codesign --verify --strict` 与 `-d --verbose=4` 验证 `/Applications/Docker.app` 与 `/Applications/Docker.app/Contents/MacOS/uninstall` 均通过且 `TeamIdentifier=9BNSXJN65R`。
