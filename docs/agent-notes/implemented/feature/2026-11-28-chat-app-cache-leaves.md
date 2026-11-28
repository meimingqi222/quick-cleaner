# Agent Note: 微信、QQ 只清缓存叶子，聊天记录、收到的文件和登录态不入表

Status: implemented

## Problem

用户要求在智能清理里加入微信和 QQ 清理，并强调要非常小心。两款应用都把可重建缓存和用户数据放在同一棵目录下：微信 4.x 的 `%USERPROFILE%\xwechat_files\<wxid>` 同时有加密聊天库 `db_storage`、收到的图片/文件 `msg`、按月缓存 `cache`；QQ NT 的 `Documents\Tencent Files\<qq>\nt_qq` 有 `nt_db` 与 `nt_data`。很多网上教程把 `Image`、`Video`、`FileRecv`、`msg` 说成「可清理」，那些是收到的媒体和文件，可能是这台电脑上唯一的副本，过期后也下载不回来。

## Decision

只收 Mole for Windows 在真机上实测过、并默认勾选的缓存叶子：

- 微信 4.x：`rules/windows.toml` 的三条 `named_directories` 规则，只取 `%APPDATA%\Tencent\xwechat\radium\web\profiles\<profile>\` 下的 `Cache`、`Code Cache`、`GPUCache`。同级的 `Local Storage`、`IndexedDB`、`Network`、`Service Worker` 是网页登录态和数据，不取。
- macOS 微信 4.x：`rules/macos.toml` 只取容器 `com.tencent.xinWeChat/Data` 下 `Documents/app_data/radium/web/profiles/<profile>/Cache`（预选）、`Documents/app_data/log`（预选）和 `.wxapplet/WMPF`（小程序运行框架，删后要重下，只展示不预选）。这些规则锚在新根 `app_containers`（`~/Library/Containers`）上，`UserRuleRoots` 只在 `ProbeFullDiskAccess` 成功时才给出这个根；没有完全磁盘访问时规则根本不读容器，不会弹「访问其他 App 的数据」。探测本身只打开 TCC.db、Mail、Safari，不碰任何容器。
- QQ NT：`%APPDATA%\QQ\Cache`、`Code Cache` 本来就由现有的 Electron 签名探测（`chromiumAppTargets`）找到，本次不新增规则，只用回归测试锁住「只取叶子、不碰 `global\nt_data`、`Local Storage`」。

没有声明所属进程（`owner_processes_*` 只允许浏览器行）：Windows 缓存按文件独占删除（P120），微信/QQ 运行时被占用的文件会被跳过，不会删坏正在用的缓存。清理前能否按应用询问关闭，取决于占用采样有没有抓到它们的文件锁，未在真机验证。

## Alternatives considered

- 清 `xwechat_files\<wxid>\cache`、`temp` 或旧版 `WeChat Files\<wxid>\FileStorage\Cache`：社区文章说是缓存，但没有可靠实测，且有资料提到微信靠这些缓存加速打开历史消息，格式私有；没有实测证据前不收。
- 清 `%APPDATA%\Tencent\xwechat\log` 的 `.xlog`：Mole 只删一周前的文件，规则引擎没有按文件年龄筛选目录内容的能力，整目录删会带走当天正在写的日志，本次不收。
- 把聊天数据目录加入 `IsProtected`：会连带禁止用户在磁盘透镜里手动整理自己的聊天文件，超出本次范围；智能清理的发现路径本来就到不了这些目录，测试锁住即可。
- macOS 上不看权限直接扫容器：没有完全磁盘访问时会弹系统隐私提示，智能清理一扫就打断用户。
- macOS 的 `Service Worker/CacheStorage`：Mole 也清，但 `named_directories` 只能选单段目录名，整个 `Service Worker` 里还有注册数据库（状态），本次不收。
- macOS QQ 容器：没有实测清单，不收；`~/Library/Caches/com.tencent.qq` 本来就由通用 `~/Library/Caches` 扫描覆盖。

## Consequences

智能清理在 Windows 上新增三类默认勾选行（每个 profile 一行，标签带 profile 名）；macOS 授予完全磁盘访问后新增微信缓存、日志和不预选的小程序缓存，授权后的下一次扫描生效。微信 3.x、QQ 旧版和 macOS 的 QQ 容器暂不覆盖。以后新增聊天应用目标时，必须先有实测清单，并把同级的状态目录写进同一个测试的反例。

## Verification

- `internal/core/scan_providers_test.go::TestWindowsChatAppTargetsAreOnlyCacheLeaves`
- `internal/core/scan_providers_test.go::TestMacWeChatContainerTargetsNeedFullDiskAccessAndStayOnCaches`
- `internal/core/scan_providers_test.go::TestContainerRootFollowsFullDiskAccess`

Proved: 两次制造型红跑。去掉三条微信规则，测试红成 `cache leaf not offered: .../profiles/multitab_a1/Cache` 等三行，见 `docs/agent-notes-evidence/2026-11-28-wechat-cache-missing-red.log`；把 `Cache` 规则的选择改成整 profile 目录（`kind = "children"`），测试红成 `chat app target outside the cache leaves: .../profiles/multitab_a1`，见 `docs/agent-notes-evidence/2026-11-28-wechat-cache-scope-red.log`。恢复后同 focused 测试转绿，见 `docs/agent-notes-evidence/2026-11-28-wechat-cache-green.log`。

macOS 同样两次制造型红跑：去掉 `ProbeFullDiskAccess` 判断（只留 darwin），`TestContainerRootFollowsFullDiskAccess` 红成 `container root without access`，见 `docs/agent-notes-evidence/2026-11-28-wechat-mac-fda-red.log`；把容器 `Cache` 规则改成整 profile 目录，`TestMacWeChatContainerTargetsNeedFullDiskAccessAndStayOnCaches` 红成 `container target outside the cache leaves: .../profiles/p1`，见 `docs/agent-notes-evidence/2026-11-28-wechat-mac-scope-red.log`；恢复后两条同 focused 转绿，见 `docs/agent-notes-evidence/2026-11-28-wechat-mac-green.log`。

测试在 macOS 上以 `osName = "windows"` 跑真实规则与发现代码；没有在装了微信/QQ 的 Windows 或 Mac 真机上扫描过，也没有验证完全磁盘访问下读取容器确实不弹提示；路径依据是 Mole 在 macOS 26 上的实测（Mole `lib/clean/app_caches.sh` 的 `clean_wechat_container_caches`）、 Mole for Windows 的实测清单（mole.fit/windows/blog/wechat-storage-windows）与 Mole CLI windows 分支 `lib/clean/caches.ps1` 的 QQ 条目。
