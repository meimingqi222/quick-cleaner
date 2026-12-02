# Agent Note: 更新改用 MyGo 内置更新器，旧资产名保留为桥接

Status: implemented

## Problem

应用自带一整套更新器（GitHub API 查 release、按资产名选 zip、校验 `.sha256`、解压、平台 helper 换文件），与 MyGo v0.10.0 内置的 `mygo.Updater` 功能重叠。后者有 ed25519 签名的清单、增量包、macOS 退出后换 bundle，并且由 `mygo build` 一并生成发布产物。

## Decision

- 升级到 `github.com/egoist/mygo v0.10.0`，以 `tool` 指令固定 CLI（`go tool mygo`），打包配置在 `mygo.json`。
- 删除 `internal/core/updater_http.go`、`updater_archive.go` 与 `internal/platform/updater*.go`；`internal/core/updater.go` 只保留状态模型。`internal/ui/update_controller.go` 通过 `UpdateService` 调用，`internal/app/dialogs.go` 的 `mygoUpdates` 包装 `mygo.Updater`。
- 检查从不下载；点「下载」才 `Install`（MyGo 的 Install 会直接替换磁盘上的应用），装好后 `App.Relaunch()`。
- Windows 单实例：`App.Relaunch` 在旧进程退出前就启动新进程，旧进程还拿着互斥量，新进程会只唤醒它然后退出。`OnQuit` 里调用 `platform.ReleaseInstance()` 先释放互斥量和唤醒事件。
- 发布：`.github/workflows/release.yml` 用 `go tool mygo build -upload` 产出并上传 `update-<target>.json` 与 tar.gz；同一份签名产物再按旧名重新打包成 `quick-cleaner-windows-x86_64.zip`、`quick-cleaner-macos-{universal,aarch64,x86_64}.zip` 和 `.sha256`，让 v0.0.24 及更早的更新器还能升到新版。全部上传完才发布草稿，因为清单走 `releases/latest/download`。
- 版本号同时写在 `internal/app` 的 `Version` 与 `mygo.json`：`mygo build` 按后者给清单标版本，应用按前者比较。测试和 release 的 tag 校验都要求两者一致。
- 2026-12-02：`UpdateController.Check` 发起新一轮检查/重试时清掉旧的 `ManualCheckError`，`dialogs.go` 同步清掉状态栏上的旧错误文案；`applyUpdatePreferences` 对 `SkippedVersion`/`LastCheckAt` 指针按值比较，避免每次更新进度通知都重复保存设置并重建菜单。

## Alternatives considered

- 保留自研更新器、只升级 MyGo：两套机制并存，签名与增量都得自己做。
- 只发 MyGo 资产、不再发旧名 zip：已安装的旧版本找不到资产，永远停在旧版（P73）。
- 后台预下载：MyGo 的 Install 直接替换应用，没有「只下载不装」的步骤，所以去掉了。
- macOS bundle 改名 `QuickCleaner.app`（`name` 设为 QuickCleaner）：可执行文件名也会随之改变，旧更新器认的是 `Contents/MacOS/quick-cleaner`。保持 `name` 为 `quick-cleaner`，只在旧名 zip 里把目录改成 `QuickCleaner.app`；MyGo 更新时沿用已安装的路径。

## Consequences

更新签名私钥必须放在 CI secret `MYGO_UPDATER_PRIVATE_KEY`，并与 `mygo.json` 的 `updates.publicKey` 成对；换钥匙会让已安装版本拒绝所有新更新。从 DMG 挂载卷或只读位置运行时 `Enabled()` 为假，点版本号只打开发布页。旧名 zip 至少要保留到大多数用户都升到 MyGo 版本之后。

## Verification

- `internal/app/update_click_test.go::TestMygoConfigVersionMatchesProductVersion`
- `internal/app/update_click_test.go::TestUpdateProgressDoesNotResaveSettings`
- `internal/platform/single_instance_windows_test.go::TestReleasedInstanceLetsTheRelaunchTakeOver`
- `internal/ui/update_controller_test.go::TestUpdateRetryClearsOldManualError`

Proved: 版本一致性是制造型证据——只把 `mygo.json` 的 version 改成 0.0.25，focused 测试红成 `mygo.json version "0.0.25" != internal/app Version "0.0.24"`，见 `docs/agent-notes-evidence/2026-11-28-mygo-version-red.log`；恢复后同 focused 转绿，见 `docs/agent-notes-evidence/2026-11-28-mygo-version-green.log`。

Proved: 2026-12-02 修复前，手动检查失败后重试成功仍残留旧 `ManualCheckError`，且值相等的新指针触发重复写盘 2 次，见 `docs/agent-notes-evidence/2026-12-02-fortnight-regressions-red.log` 与 `docs/agent-notes-evidence/2026-12-02-fortnight-index-update-red.log`；修复后均通过。

`TestReleasedInstanceLetsTheRelaunchTakeOver` 只在 Windows 上编译运行，本地仅用 `GOOS=windows go vet` 检查过编译。`mygo build` 在 macOS 上构建了 darwin/universal、darwin/amd64 与 windows/amd64：清单与 tar.gz 都已生成，二进制内嵌了 feed URL，Windows exe 用的是仓库自己的 `.syso`（GUI 子系统），把 bundle 改名成 `QuickCleaner.app` 后 `codesign --verify --deep --strict` 仍通过。没有在真机上跑完整的端到端更新，也没有跑 release 工作流。
