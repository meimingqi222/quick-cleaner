# Pitfalls

反复踩过、根因不直观、以后很容易改回去的坑。

**不要整份读。** 提交前用 `python scripts/pitfalls-for-path.py --staged` 列出 `Paths:` 覆盖本次改动的条目，逐条核对；新增门槛与写法见仓库根目录 [`AGENTS.md`](../AGENTS.md) 的「Commit 前必做」。

每条都有 `Note:`（决策与测试所在的 note）和 `Paths:`（守卫所在的文件、目录或 glob），两者由 `scripts/check-pitfall-notes.py` 校验。守卫代码已不存在的条目移到 [`PITFALLS-archive.md`](PITFALLS-archive.md)，编号不复用。

较早的条目写于 Rust 参照树时期（该树已于 2026-11-01 删除）。其中的 `.rs` 路径和 Rust 测试名是历史记录；约束本身仍然适用于对应的 Go 代码。

---

## P1 未加引号的 UninstallString 不能把目录当成 exe

Note: `2026-10-05-unquoted-uninstall-strings.md`
Paths: `internal/residuals/apps.go`

- **症状**：点卸载，官方卸载窗口弹不出来。日志类似：
  ```text
  开始卸载「PDF转换阅读器」，命令行: C:\Program Files (x86)\pdfcvt\uninstall.exe
  卸载失败：启动卸载程序失败（C:\Program Files）: 拒绝访问。 (os error 5)
  ```
  用户会以为是软件自带卸载器坏了。卸载器文件其实在，是我们没启动对。
- **根因**：Windows 注册表里的 `UninstallString` **经常不给路径加引号**。按空格从左往右拼接、用 `Path::exists()` 判断「命中」时，会先撞上真实存在的**目录**：
  - `C:\Program Files (x86)\pdfcvt\uninstall.exe`
  - 前缀 `C:\Program Files` 是文件夹，`exists() == true`
  - `CreateProcess("C:\Program Files")` → 拒绝访问，窗口永远不出现
- **防护**：
  - [`split_command`](../src/core/apps.rs) 的生产路径必须用 `Path::is_file()`，目录不算命中。
  - 注释里写的是「第一个拼出来确实存在的**文件**」，不要改回 `exists()`。
  - 测试：`directory_prefix_must_not_win_over_the_real_exe`、`unquoted_program_files_x86_is_not_a_directory`（`core::apps::command_tests`）。
- **改 `split_command` / 卸载启动 / 任何解析 UninstallString 的代码时**：
  - 禁止把 `is_file()` 改回 `exists()`。
  - 禁止按第一个空格切路径。
  - 禁止删掉或放宽上面两条测试。
  - 新增解析逻辑必须覆盖 `C:\Program Files (x86)\…\uninstall.exe` 这种中间有目录前缀的未加引号路径。

---

## P2 隐形占位块必须和真卡片有一样的内边距与边框

Note: `2026-10-28-status-card-placeholder.md`
Paths: `internal/ui/status_page_cards.go`

- **症状**：状态监控页 4×2 的卡片网格，**下排的卡片比上排明显宽**（真机
  实测上排四张各 235px、下排两张各 255px），两排边缘对不齐，像布局坏了。
- **根因**：末行不足四张时用「空 div + `flex_1` + `min_w`」补位。flex 的
  base size 会被**自身 padding + border 之和托底**（taffy 的
  `child.flex_basis = child.flex_basis.max(padding_border_sum)`，Chrome 和
  Firefox 行为一致）：
  - 真卡片 `p_5` + `border_1` → base size 被托到 42px
  - 空占位块 → base size 0
  - 剩余空间四等分，每人拿到同样的增量，于是真卡片比占位块**恒定宽 42px**
  - 满行（四张真卡）时人人都有这 42px，所以只有不满的那一行会出问题
- **防护**：
  - [`card_rows`](../src/ui/views/status/cards.rs) 的占位块必须写成
    `div().flex_1().min_w(px(CARD_MIN_W)).p_5().border_1()`，和
    [`status_card`](../src/ui/views/status/cards.rs) 的盒子度量逐项对齐。
  - 卡片外壳只能从 `status_card()` 来，不要在各张卡里重抄一份
    `flex_1 / min_w / p_5`——抄一份就多一个和占位块跑偏的机会。
- **改卡片网格时**：
  - 禁止把占位块「简化」回没有内边距的空 `div`。
  - 改 `status_card()` 的 `p_5` / `border_1` 时，占位块要跟着一起改。
  - 加减卡片（比如某平台读不到 GPU）后，必须实机看一眼两排宽度是否一致，
    别只看满行的那次。

---

## P3 卡片徽章不能靠「文字自己会缩」

Note: `2026-10-05-os-version-badge-width.md`
Paths: `internal/core/status.go`, `internal/ui/status_page_cards.go`

- **症状**：健康概览卡片右上角的系统版本徽章画到了卡片**外面**，压在旁边
  那张卡的位置上。Windows 上必现，macOS 上不明显。
- **根因**：两处叠加。
  1. 内容长度是平台相关的：macOS 的 `long_os_version()` 是 "macOS 15.6"，
     Windows 是 "Windows 11 Home China"（中文 SKU 更长），按 macOS 的长度
     配的版面到 Windows 就装不下。
  2. gpui 的 `text_ellipsis` 靠不住：nowrap 文字第一次测量（`MaxContent`）
     的结果会被缓存，之后拿到确定宽度时不会重新截断，于是既不省略也不换行，
     直接画出去。
- **防护**：
  - 源头先瘦身：[`short_os_name`](../src/core/status.rs) 只留「系统 + 版本号」，
    测试 `os_name_keeps_version_and_drops_the_sku`。
  - 版面兜底：徽章走 `header_chip`（可收缩 + `truncate`），卡片外壳
    `status_card()` 带 `overflow_hidden`，画出去的部分一定被裁掉。
  - 进程表同样要守列边界：详情展开会压缩名称列，名称文本可收缩并截断，
    端口与分组数量不收缩，三种行的名称列都要裁剪；回归用例及验收状态见 Note。
- **改状态卡片文案时**：
  - 禁止假设「文字长了会自动省略」，gpui 这条路在这里不通。
  - 禁止拿 macOS 的字符串长度当版面依据，两边的系统名不一样长。
  - 往徽章里塞新内容前，先在 Windows 中文系统上看一眼。

---

## P4 WMI 方法入参的 `uint32` 在 VARIANT 里是 `VT_I4`

Note: `2026-10-05-wmi-uint32-variant-type.md`
Paths: `internal/platform/wmi_windows.go`

- **症状**：调 WMI 方法（联想传感器的
  `LENOVO_OTHER_METHOD.GetFeatureValue(IDs)`）**每一次**都返回
  `0x80041005`（`WBEM_E_TYPE_MISMATCH`）。类可读、对象路径拿得到、权限也
  对，就是调不动。错误码指向「参数类型不匹配」，很容易往「是不是要管理员」
  「是不是这台固件不支持」上想——实测在这两条岔路上各绕了一轮。
- **根因**：MOF 里写的是 `uint32`，于是按 `VT_UI4` 填 VARIANT。但 **WMI 只
  用自动化（Automation）兼容的那一小撮 VARIANT 类型，无符号 32 位不在其
  中**：CIM 的 `uint32` 在 VARIANT 里一律是 `VT_I4`，按位塞进有符号的
  `lVal`。同理 `uint16` → `VT_I4`，`uint64` / `sint64` → `VT_BSTR`（字符串）。
- **防护**：
  - [`Wmi::call_number_with_args`](../src/platform/windows/wmi.rs) 的
    `Arg::Number` 固定填 `VT_I4`，注释里写明了为什么。
  - `Put` 的第四个参数传 0：往实例上写时类型取自类定义，自己再指定一遍
    只会多一处对不上的机会。
  - 自检：[`examples/thermalprobe.rs`](../examples/thermalprobe.rs) 里那段
    `root\default:StdRegProv.EnumKey(hDefKey, sSubKeyName)`——普通用户就能
    调，`ReturnValue = 0` 说明「取类定义 → GetMethod → SpawnInstance →
    Put → ExecMethod」整条链是通的。厂商类要管理员，没有这段自检就分不清
    「参数塞错了」和「没权限」。
- **改 WMI 调用时**：
  - 禁止按 MOF 的字面类型去挑 VARIANT 标签，先查 CIM→VARIANT 的映射。
  - 入参**要么全给要么别给**：漏掉一个可选参数（比如 `EnumKey` 的
    `sSubKeyName`）会得到 `0x80041008`（`WBEM_E_INVALID_PARAMETER`），和
    类型写错的报错很像，但根因完全不同。
  - 半同步查询（`WBEM_FLAG_RETURN_IMMEDIATELY`）的失败在 `Next()` 上报，
    不在 `ExecQuery` 上。把 `Next()` 的负 HRESULT 当成「枚举完了」，
    「没权限」就会伪装成「没有实例」——这个坑本身也踩过一次。

---

## P5 Windows 目录也有只读位，`RemoveDirectory` 对只读目录直接 access denied

Note: `2026-10-05-readonly-directory-deletion.md`
Paths: `internal/cleaner/cleaner_files.go`

- **症状**：`go/pkg/mod` 清理失败清单里一长串
  `拒绝访问 (os error 5)`，路径全是**目录**（`…@v1.2.3`、`.github`、
  `.circleci`）。同批日志显示文件已经删掉了不少，但空壳目录留下，父目录
  报 `目录不是空的 (os error 145)`。用户看起来像「整个 go 缓存清不掉」。
- **根因**：Go 工具链故意把 module 目录设成 `FILE_ATTRIBUTE_READONLY`
  防意外修改。文件侧的 `remove_file_forcing` 早就 `clear_readonly` 再重试；
  **目录侧以前直接 `std::fs::remove_dir`，漏了清只读**。Windows 的
  `RemoveDirectory` 对带只读位的目录返回 `ERROR_ACCESS_DENIED`，不是
  Unix 那种「目录只读照样能删里面的文件、也能 rmdir 空目录」。
- **防护**：
  - [`remove_dir_forcing`](../src/core/cleaner.rs)：先试删 → 清目录只读位 →
    重试。`delete_tree` 的目录出口必须走它，不要写回裸 `remove_dir`。
  - 测试：`deletes_readonly_directory_shell`（`core::cleaner::tests`）——
    只读目录 + 里面的文件，整棵树必须删干净。
- **改 `delete_tree` / 目录删除时**：
  - 禁止把目录删除「简化」成单次 `std::fs::remove_dir`。
  - 禁止假设「文件的 clear_readonly 已经够了」——目录属性是另一回事。
  - 新增任何「先删内容再删自己」的路径，出口都要过 `remove_dir_forcing`。

---

## P6 应用写在日志目录上的 Deny Delete ACL，提权后要先拆再删

Note: `2026-10-05-deny-delete-acl-override.md`
Paths: `internal/cleaner/cleaner_files.go`, `internal/platform/fileops_windows.go`

- **症状**：WorkBuddy 进程早已退出（`Get-Process` 查不到），但
  `~/.workbuddy/logs/2026-09-06` 仍删不掉。`Get-Acl` 能看到：
  ```text
  LAPTOP-…\USER  Deny  DeleteSubdirectoriesAndFiles, Delete
  ```
  手动 `Remove-Item` 报 Access denied。清理日志里是
  `拒绝访问 (os error 5)`，不是 `os error 32`（句柄占用）。
- **根因**：应用用 DACL Deny 做防删，进程退了 ACL 还在。以前的删除路径
  只试一次 `remove_file` / `remove_dir`，拿到 PermissionDenied 就记失败
  放弃。**提权进程本来可以 takeown + icacls 拆掉 Deny 再删**——没有进程
  占用时这不是「系统不让删」，是我们没走完该走的步骤。
- **防护**：
  - [`force_delete_access`](../src/platform/windows/security.rs)：takeown
    `/a` + **`icacls /remove:d`（当前用户 SID + Everyone）** +
    `icacls /grant *S-1-5-32-544:F /c /q /l`，只修当前节点，每条命令最多两秒。
    禁用递归与继承授权（P43）。用 SID 不用组名
    （中文系统上「Administrators」本地化后按名字授权会静默失败）。
  - **不能只 `/grant`**：Windows AccessCheck 把命中的 Deny 当权威，
    后面的 Allow 盖不回去。WorkBuddy 日志实机就是「Deny Delete + Allow
    FullControl 并存」——只加 Administrators Full 仍然删不掉。
  - 接线位置：[`remove_file_forcing`](../src/core/cleaner.rs) /
    [`remove_dir_forcing`](../src/core/cleaner.rs)，**只在
    `ErrorKind::PermissionDenied` 时触发**。error 32（句柄占用）改 ACL
    也解不开，不要误走这条慢路径。
  - Deny `(D,DC)` 常写在**父目录**上。删子文件失败时，叶子上 icacls 往往
    仍返回成功（叶子本来没有 Deny），不能据此跳过父目录。必须叶子拆完再
    删、仍失败才拆未受 `is_protected` 保护的父目录再删。
  - 未提权时 `force_delete_access` 直接返回 false，不空跑子进程。
  - macOS 恒 false（没有这种 Deny Delete 防删形态），门面契约两平台同签名。
- **改删除失败重试时**：
  - 禁止对所有失败一视同仁地跑 takeown/icacls——必须区分
    PermissionDenied 与 sharing violation。
  - 禁止把 `/remove:d` 改回只 `/grant`——那是 AccessCheck 语义，不是实现细节。
  - 禁止在未提权时也去起 `takeown`（会弹 UAC 或直接失败，还拖慢整批）。
  - 禁止把 `force_delete_access` 从门面契约里拿掉——拿掉后 macOS 编不过，
    或 Windows 上静默不再有 ACL 补救。
  - 禁止把「只对失败的那条叶子拆 ACL」当成已经够了——目录级 DC Deny 不会
    出现在子文件的 DACL 上。

---

## P7 PendingFileRenameOperations 里的路径重启前谁都删不掉

Note: `2026-10-05-pending-reboot-delete-paths.md`
Paths: `internal/residuals/apps_residual_clean_windows_policy.go`, `internal/platform/apps_residual_clean_windows.go`

- **症状**：卸载后残留目录（百度网盘
  `AppData\Roaming\baidu\BaiduNetdisk\YunShellExtV164.dll.<时间戳>`）反复
  清理失败。日志：`SHFileOperationW 返回 0x0000007C`；`Remove-Item` 报
  Access denied。ACL 上用户是 FullControl、没有 Deny，takeown 也失败。
- **根因**：卸载器（或 Windows 文件替换）用
  `MoveFileEx(MOVEFILE_DELAY_UNTIL_REBOOT)` 把锁住的 shell 扩展挂到
  `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\
  PendingFileRenameOperations`，条目形如 `*1\??\<path>`（`*1` = 重启删除）。
  **登记之后到重启之前，系统拒绝一切删除/改名**，与 ACL 无关。
- **防护**：
  - [`is_pending_reboot_delete`](../src/platform/windows/residuals.rs)：
    读 REG_MULTI_SZ，匹配 `*1\??\<归一化路径>`。
  - [`clean_residuals`](../src/platform/windows/residuals.rs)：命中时记
    [`CleanResult::ManualAction`]，不记 Failed——重试无意义，出路是重启。
  - 状态文案：`tr_status_residual_cleaned_manual` 写明「需重启后由系统清除」。
- **改残留清理 / 删除失败分类时**：
  - 禁止把 pending-delete 当成普通 Access denied 去走 ACL 补救（白跑 takeown）。
  - 禁止把它记进 `failed` 并自动重开重试对话框。
  - 重启后 Windows 会自己删；残留扫描在重启后不应再报这些路径。

---

## P8 见过卸载进程再没了，15s fail-fast 会误杀慢 UAC

Note: `2026-10-05-uninstall-orphan-wait-windows.md`
Paths: `internal/residuals/apps_uninstall_registered.go`

- **症状**：Inno/NSIS 卸载，UAC 还在等用户点是，界面已经报卸载失败。用户读提示
  或离开座位超过十几秒必现。`--no-elevate` 或用户范围再提权时更容易碰到。
- **根因**：`saw_procs` **只统计 `wait_for_uninstall_settled` 环里见过的进程**，
  不含已经 `child.wait()` 掉的父进程。所以「父进程 exit 0 → 直接等 UAC」
  （`child_ok && !saw_procs`）本来就不会 fail-fast。会误杀的是**两阶段**：
  父进程拷到临时目录并拉起第二阶段（stem 仍是 `unins000`，环里 `saw_procs=true`），
  第二阶段再 `RestartElevated` 退掉，UAC 弹出来时进程列表是空的。
  这和「用户点了取消、向导退干净」信号完全一样，只能靠超时区分。
  安装目录里的应用进程在 UAC 期间被关掉，也会走进同一条 `ProcsVanished`。
- **防护**：
  - [`uninstall_orphan`](../src/platform/windows/apps.rs) 把两种空等拆开：
    `FailedCommand`（命令失败且从未见进程）15s；`ProcsVanished` 120s。
  - `child_ok && !saw_procs` 仍是 `None`，交给 30 分钟总超时。
  - 测试：`uac_gap_is_not_orphaned`、`wizard_ran_then_exited_is_orphaned`
    （断言 `ProcsVanished` 的超时 ≥ 60s 且长于失败命令）、
    `failed_command_without_process_is_orphaned`。
- **改卸载收尾等待时**：
  - 禁止把 `ProcsVanished` 和 `FailedCommand` 合成同一个 15s。
  - 禁止把 `saw_procs` 理解成「含 child.wait() 那个父进程」——那样会把
    普通 UAC 空窗也判成空等。
  - 禁止为了「取消更快返回」把 `ProcsVanished` 压回十几秒。

---

## P9 自动更新：macOS 回退不能跨架构，helper 必须离开父进程

Note: `2026-10-05-updater-arch-fallback-and-detach.md`
Paths: `internal/core/updater.go`, `internal/ui/update_controller.go`, `.github/workflows/release.yml`

- **症状**：Intel Mac 在没有 universal zip 时可能装上 aarch64 包，重启打不开。
  或用户点安装后应用退出，新版本没换上，只剩 `QuickCleaner.app.old`。
- **根因**：
  1. 候选列表把 `aarch64` 写在 `x86_64` 前面，且两种 Mac 都订阅同一份列表。
  2. 替换脚本是父进程的子进程；`cx.quit()` 后会话 SIGHUP（macOS）或 job
     结束（Windows）会把 helper 带走。死在 `mv` 之后、`cp` 之前，磁盘上
     没有可启动的主程序。
- **防护**：
  - [`candidate_asset_names`](../src/core/updater.rs)：universal 之后只跟本架构
    zip。测试 `mac_fallback_never_crosses_architecture`、
    `intel_mac_does_not_pick_aarch64_when_universal_missing`。
  - macOS helper：`setsid` + `trap '' HUP` + stdio 接到 `/dev/null`。
  - Windows helper：`CREATE_NEW_PROCESS_GROUP | CREATE_BREAKAWAY_FROM_JOB`，
    job 不允许 breakaway 时去掉该标志再 spawn。
  - 2026-11-28 起更新由 MyGo 内置 `mygo.Updater` 安装（见
    `2026-11-28-mygo-builtin-updater.md`）：每个构建目标内嵌自己的
    `update-<target>.json`，universal 与单架构各订阅各的，不存在跨架构回退；
    macOS 换 bundle 的脚本由 MyGo 在退出后执行。上面的 Rust 防护是历史记录。
- **改更新安装交接时**：
  - 禁止把「另一个 CPU 的包」放进任何目标的清单或旧名 zip 当 fallback
    （release 里 `aarch64` 只能装 `darwin-arm64` 的产物，`x86_64` 只能装 `darwin-amd64`）。
  - 禁止再改回「裸 spawn bash/powershell、不脱离父进程」的自研 helper。

---

## P14 未登记应用：快捷方式证明能启动，不证明拥有父目录或能卸载

Note: `2026-10-04-unregistered-windows-apps.md`
Paths: `internal/residuals/apps_discovery.go`, `internal/residuals/discovered_residual_portable.go`, `internal/residuals/source_adapter.go`

- **症状**：Hermes 源码安装没有 ARP 卸载登记，应用列表找不到它。直接把快捷方式目标的父目录作为安装目录，会误删下载或共享工具目录。
- **防护**：未登记应用保存精确 exe 与快捷方式证据；普通 portable 默认只移除这些文件。同名数据和注册表不默认勾选。官方卸载必须匹配内容与布局适配器，执行前复核，用程序树外运行时调用官方保留数据模式。
- **禁止回退**：不能因名称匹配授权卸载，不能猜 `uninstall.*` 执行，不能从未知 exe 推断父目录所有权；无 ARP 和退出码 0 均不能代替安装产物消失。短路径和 verbatim 路径必须先规范化。
- **测试**：`src/platform/windows/app_discovery.rs` 中的 Hermes 无 ARP、portable 父目录、数据置信度、官方进程保留数据及空操作后验证清理测试。

---

## P15 Windows 陈旧 SQLite 的原始占用探测不能回调活库安全判定

Note: `2026-10-04-windows-sqlite-probe-recursion.md`、`2026-10-05-live-database-crash-leftover-channel.md`
Paths: `internal/cleaner/database_guard.go`, `internal/platform/inuse_windows.go`

- **症状**：陈旧 SQLite 删除测试栈溢出；增大线程栈也无效。
- **根因**：`is_live_database → looks_like_crash_leftover → is_open → spot_check_without_handle_probe → is_live_database` 递归。
- **防护**：Windows 原始占用探测独立使用排他共享打开；真实占用返回 true，未知错误与链接返回 None，不回调 safety。保留活库闸门及陈旧且确定无人占用时的例外。
- **禁止回退**：不能将原始探测接回 spot-check 策略；不能把未知占用改成无人占用；不能靠增加栈大小处理递归。
- **测试**：`delete_tree_cleans_stale_nested_sqlite_family` 与 `stale_sqlite_raw_probe_is_nonrecursive_and_detects_shared_handles`（真实共享句柄）。

---

## P16 Hermes 外置依赖与半卸载：最后才能删除安装记录

Note: `2026-10-04-hermes-split-install-uninstall.md`
Paths: `internal/residuals/source_install_flow.go`, `internal/residuals/source_install.go`, `rules/hermes.toml`

- **症状**：官方 lite 卸载退出 0，启动器或源码已删，但外置 venv、工具与 Gateway 登记还在；应用又从列表消失，无法重试。
- **根因**：依赖位于 `installs/<源码规范路径 SHA256 前16位>` 和 `tools`，不是源码子目录。官方模块可能吞掉错误，删除模块自身不证明卸载完成。
- **防护**：核验源码或精确安装记录；允许缺失 exe/源码/运行时的恢复发现；先清已确认产物并复核登记，最后删 facts 和安装状态。安装器、构建进程、命名 profile 或新共享引用会阻止危险清理。文件仍统一由 core cleaner 执行。
- **禁止回退**：不能递归删除数据 home；不能从 `hermes-agent` 名字授权恢复；不能提前删除 retry 证据；不能按 Gateway 名称删除任务；不能清其他安装引用的 tools；不能把读失败当作已不存在。
- **测试**：`half_uninstalled_hermes_and_dead_shortcuts_remain_discoverable`、`late_failure_keeps_install_record_for_recovery`、`stale_residual_scan_cannot_remove_newly_shared_tools`、`gateway_task_cleanup_requires_exact_installation_action`。

---

## P17 Windows 降权启动：登记长命令超过原生接口限制

Note: `2026-10-05-windows-desktop-user-long-command.md`
Paths: `internal/platform/app_process.go`, `internal/platform/app_process_windows.go`

- **症状**：Hermes 卸载动画结束，启动器已删，程序依赖和恢复记录仍在；降权启动报参数错误 `-2147024809`。
- **根因**：`CreateProcessWithTokenW` 命令行最多 1024 个 UTF-16 单元，普通 `Command` 成功不能证明降权调用成功。后续登记清理脚本比官方 Python 调用长。
- **防护**：长命令以 JSON 参数数据交给固定桌面用户 dispatcher；保留 SID 核验、原始引用和工作目录，禁止管理员回退。调用失败立即保存 OS 错误，随后才释放环境块。失败显示原因并保留重试记录。
- **禁止回退**：不能恢复直接传入长脚本，不能把参数拼成脚本源码，不能用动画结束或退出码替代登记核验；不能只测非提权启动。
- **测试**：`registration_cleanup_handles_quoted_paths_and_preserves_unrelated_values` 必须经过真实启动器，并在管理员测试进程中验证；`long_desktop_command_preserves_arguments_cwd_exit_and_cleans_staging` 验证真实子进程回执。

---

## P19 相同路径去重必须合并全部约束

Note: `2026-10-05-duplicate-rule-constraints.md`
Paths: `internal/core/cleaner_targets.go`, `internal/core/plan_rule.go`, `internal/core/scan_providers.go`

- **根因**：只取第一条会丢保留项或隐藏处置冲突；UI 合并不能保护 core 的其他调用者。
- **防护**：先在 core 合并，再执行；推荐取交集，保留项和归属证据取并集。处置、身份或快照冲突阻止目标，不能按加载顺序决定。Unix 仍用 dev/ino 复核，不加 mtime/len 相等约束。
- **测试**：`duplicate_scan_policies_cannot_silently_select_a_deletion_method`、`core_duplicate_merge_preserves_every_rule_in_both_orders`。
- **动态来源**：提供者必须显式提交类型化范围/资源参数和具名配置策略，不得恢复类别或 URI 操作推断。策略观察冻结，缺失和处置冲突阻止。Note: `2026-10-05-runtime-provider-policies.md`。

---

## P20 已尝试生态命令后，超时不能回退裸删

Note: `2026-10-05-owner-command-timeout.md`
Paths: `internal/core/owner.go`, `internal/core/plan_flow.go`

- **根因**：Go/pnpm 变更命令的 `?` 将超时传成 None，cleaner 把它当成 owner 不适用，继续删未知状态的 store。
- **防护**：None 只用于执行前缺工具或范围失配；已尝试清理必须返回 Some(false) 阻止回退。完成按原生资源状态核验，读失败不能当不存在。
- **测试**：`attempted_owner_timeout_never_grants_filesystem_fallback`、`owner_completion_checks_resource_state_after_zero_exit`、`remove_verifies_exact_reference_and_rejects_unknown_inventory`。

---

## P21 外置运行环境与恢复记录不能作为同一步树删除

Note: `2026-10-05-install-record-last.md`、`2026-10-05-capability-plan-lifecycles.md`
Paths: `internal/residuals/source_install_flow.go`, `internal/core/plan_flow.go`

稳定期不能把刻意留到最后的恢复记录要求为已消失。精确豁免与最终完整核验的决策及真实扫描库存红跑绑定见 Note: `2026-10-05-settle-window-inside-lifecycle.md`。

- **根因**：installs 状态里同时含 environments 和 facts；把整个状态目录留到最后，会在运行环境还存在时完成核验，最终失败又可能先删 facts。
- **防护**：补充清理先移除拥有的依赖子项，保留 facts 所在子树；核验后才清记录。最后一步前复查进程与共享引用。规则不能重排五步骤依赖。
- **测试**：`verification_runs_after_runtime_cleanup_and_before_record_removal`、`late_failure_keeps_install_record_for_recovery`、`lifecycle_keeps_retry_records_after_any_dependency_failure`。
- **报告约束**：源码五步骤经共用能力 runner 执行，失败或取消必须保留已执行结果和原始原因并阻止依赖步骤；`source_runner_reports_fixed_dependencies_and_preserves_failure_reasons` 覆盖所有失败位置、取消和缺失扫描事实。不能为返回兼容 Result 丢弃失败报告，也不能重建扫描授权。

---

## P22 Worktree 不能整删容器，登记只能精确清理

Note: `2026-10-05-exact-worktree-registration.md`、`2026-10-05-protected-worktree-discovery.md`
Paths: `internal/core/worktrees.go`, `internal/core/rule_directories.go`, `internal/cleaner/safety.go`

- **发现与删除一致**：会话资源被 core safety 保护时，开发分类生成也必须调用同一安全判定排除；不能为了让目标“能清”放宽保护或表级不变量。隔离测试 `owned_agent_session_worktrees_are_filtered_by_core_safety` 验证先可发现、出现归属证据后排除，并保留 checkout 和 Git admin；原有 `every_target_has_cleanable_contents` 继续约束整表。

- **症状**：Maka 创建的 `copilot-api` worktree 漏检；旧清理只删 agent 的 worktrees 目录，Git 登记仍指向已删除的 checkout。
- **根因**：把固定容器当垃圾目录，未核对 `.git → admin/commondir → admin/gitdir` 双向关联。Windows canonicalize 的 `\\?\` 前缀也会使 Git 参数和路径保护失配。
- **防护**：在已知 agent 容器浅层枚举逐个 worktree，遇到仓库根停止；扫描不启动 Git、不查状态、不遍历源码。执行前核对身份、关联、锁、未提交/未跟踪/忽略文件与子模块；普通驱动器路径交给 Git 和 safety。文件仍经 core cleaner 删除，确认目录消失后用无 force 的 `git worktree remove -- <精确路径>` 清登记，核验 admin 条目消失。
- **禁止回退**：不能用仓库级 `prune --expire now` 影响其他登记；不能凭退出码 0 认为清理完成；不能在核验失败或命令超时后回退裸删；不能将链接 worktree 退化成普通 Tree。失败删除保留登记；回收站处置拒绝此永久清理通道，避免还原后 `.git` 失效。
- **测试**：`cleanup_removes_exact_registration_and_preserves_other_stale_entries`、`dirty_locked_and_changed_registration_never_fall_back_to_deletion`、`discovery_only_lists_linked_checkouts_and_stops_at_repository_roots`。
- **统一流程约束**：worktree 的步骤报告必须执行 checkout 消失核验，再调用精确注销，最后独立核验 checkout/登记均消失。`worktree_runner_retains_registration_after_failed_or_unverified_checkout_cleanup` 覆盖删除失败、空操作、登记变化、取消和未知占用；不能为了报告成功跳过这些依赖或把 Git 退出码当成最终完成。

---

## P23 后台 Git 弹控制台，拒删原因不能藏在长路径后

Note: `2026-10-05-hidden-background-worktree-reasons.md`
Paths: `internal/platform/process_tree_windows.go`, `internal/core/worktrees.go`, `internal/app/junk.go`

- **症状**：Windows 清理每个 worktree 时弹黑窗口；含未提交源码的 5 个 worktree 显示“仍有残留”，长路径把真正原因挤出可见范围。
- **根因**：通用超时命令入口没有 `CREATE_NO_WINDOW`；worktree 检查只返回 bool，脏文件、锁定和未知登记全部变成“占用状态未知”；原因排在完整路径后。
- **防护**：后台命令在 Windows 创建前设置 `CREATE_NO_WINDOW`，保留管道、超时和退出码；worktree 返回明确的类型化拒删原因；中英文详情优先显示原因和体积，再显示路径。含源码改动的真实 worktree 继续保留。
- **禁止回退**：不能为了无窗口丢弃 stderr 或成功核验；不能把无法核验当作可删除；不能为“清干净”放宽未提交改动保护；不能把原因移回长路径后。
- **测试**：`windows_background_command_has_no_console_and_keeps_output_and_exit_code`、`dirty_locked_and_changed_registration_never_fall_back_to_deletion`、`worktree_reason_precedes_long_path_in_both_languages`。

---

## P24 已合并的 worktree 仍可能被应用会话引用

Note: `2026-10-05-managed-worktree-reference-retirement.md`
Paths: `internal/cleaner/safety.go`, `internal/core/worktrees.go`

- **症状**：14 个干净 Maka worktree 清理后，Host 启动报 `Live subagent worktree is unavailable`，模型连接刷新失败。
- **根因**：Git 干净和分支已合并不代表应用工作区绑定已退休。Maka 启动从会话元数据恢复不可变 `subagentWorkspace`；只删目录与 Git 登记会留下活引用。
- **防护**：`core/safety.rs` 根据 workspace 中的 Maka 标记或 `runtime.sqlite` 保护 `subagent-worktrees` 和全部后代；普通目录、单文件及 worktree 清理均不能绕过。明确显示应用会话引用拒删原因。原生 `session.remove` 是目前支持的协调入口，先提交会话墓碑，再清目录、分支和 Git 登记；删除子任务聊天必须获得明确授权，不能由普通目录清理确认隐含授权。归档不会解绑。QuickCleaner 自动原生删除入口尚未集成。
- **禁止回退**：不能把“已合并”“执行结束”或“已归档”当成解绑；不能直接改运行中的 SQLite 字段；不能只检查命令退出码；原生失败或超时不得回退裸删；不能写死 `copilot-api` 或用户目录作为归属判据。
- **测试**：`managed_clean_checkout_cannot_be_deleted_without_reference_retirement`（干净 Git、迁移 workspace、单文件和 `.git` 消失仍受保护）；原有精确登记和脏目录测试继续有效。

---

## P25 安装产物同秒同长度替换能绕过 Windows 弱身份

Note: `2026-10-05-installation-stable-object-identity.md`、`2026-10-05-frozen-official-uninstall-command.md`、`2026-10-05-frozen-scan-plan-references.md`
Paths: `internal/core/plan_installation.go`, `internal/cleaner/identity_windows.go`, `internal/platform/object_identity_windows.go`, `internal/residuals/source_install_flow.go`

- **根因**：通用 TargetIdentity 在 Windows 只比较秒级 mtime 与长度；旧文件改名后，同长度的新文件可在同一秒通过复核。执行时重建产物列表还可能扩大扫描授权。
- **防护**：安装实例冻结产物范围及确认缺失状态；现状只能收缩范围，不能增加新目标。Windows 安装产物额外核验卷序列号与文件 ID，读取失败或链接/reparse 祖先不能确认身份。Unix 保持 dev/ino。通用 TargetIdentity 其他 Windows 调用点仍须后续迁移，不能称全部身份防护已完成。
- **禁止回退**：不能以修改测试长度、增加 sleep 或重建授权替代稳定身份；不能给 Unix 加回 mtime/len。
- **测试**：`frozen_installation_instances_reject_expansion_appearance_and_replacement`、`discovered_installation_plan_rejects_new_artifacts_and_keeps_snapshot`。
- **快捷方式/启动项约束**：扫描合并完成前捕获快捷方式身份，克隆沿用最终计划；补充清理每个 startup/shortcut 删除前复核冻结身份，尤其不能因登记回调前已经检查过就跳过。同内容同时间的 Gateway 启动项替换仍须保留；`supplement_retains_same_content_startup_replacement` 与 `supplement_rechecks_frozen_shortcut_after_registration_callback` 绑定此约束。确认消失可恢复，未知和未观察路径不可授权。
- **官方命令约束**：卸载命令连同样本证据（解释器、声明的 module 文件）冻结进 `CleanupPlan::official`，执行只走 `OfficialOperation::command()` 的复核结果，不能在执行时重新发现解释器或切换路线。模块文件扫描时缺失或重定向必须冻结 powershell 恢复路线——启动脚本对扫描后才出现的模块文件照样 runpy，冻结解释器路线会把「扫描后投放的代码」变成执行通道。红跑证明旧重建路径会真的拉起被替换的假 python.exe（os error 216）。
- **测试**：`frozen_official_command_rejects_replaced_interpreter`、`frozen_official_command_rejects_replaced_module`、`frozen_recovery_route_never_switches_to_late_runtime`、`missing_module_freezes_recovery_even_with_runtime`（`platform::windows::app_discovery::tests`）。

---

## 旧编号迁移区（原 AGENTS.md 摘要表，内容为一行版，待按需要补全症状/防护/测试）

---

## P26 File Provider 的 `SF_DATALESS` 目录 `stat` 正常但 `readdir` 永久卡死

Note: `2026-10-28-macos-index-incomplete-coverage.md`
Paths: `internal/platform/disk_walk_darwin.go`, `internal/platform/disk_walk_policy.go`, `internal/platform/disk_walk.go`

要靠 `getattrlistbulk` 的 `ATTR_CMN_FLAGS` 识别跳过，不能按路径名猜。

---

## P27 索引不含被跳过的子树

Note: `2026-10-28-macos-index-incomplete-coverage.md`
Paths: `internal/diskindex/disk_tree.go`, `internal/diskindex/disk_index_macos.go`, `internal/diskindex/disk_index_cache_coverage.go`

dataless / hang 集的缺项不能当成文件不存在——别把 SizeTree 的缺项当成文件不存在。

---

## P28 Unix 身份复核只认 dev+ino

Note: `2026-10-05-windows-stable-identity.md`
Paths: `internal/cleaner/identity.go`

别把 mtime/len 加回去（会永久拒删活跃文件）。与 P19 的「Unix 仍用 dev/ino 复核」同一条约束。

---

## P29 `lsof +D` 复检目录批用独立的长超时

Note: `2026-10-28-lsof-directory-timeout.md`
Paths: `internal/platform/inuse_darwin.go`

不能和文件批共用 3 秒超时。

---

## P31 孤儿残留（已卸载软件）只认 Bundle ID 名

Note: `2026-10-05-orphan-residual-bundle-id-rule.md`
Paths: `internal/app/residuals.go`

家族判据和「测不出」都不能放宽。Spotlight 不包含所有内嵌应用或开发浏览器，
扫描和清理前都要补查系统登记的真实包身份；旧登记路径不存在不是确定证据。
轮转日志不能因带多个点就被当成 Bundle ID。归属置信度与默认选择分开，
精确应用身份可以确定，但容器、应用组和用户数据仍需手动确认；共享 SDK 名称不能
被断言为已卸载应用。规则声明的共享 SDK 父目录（review_dirs）在孤儿扫描里只按
子项归因，父目录本身绝不是目标。没有应用归属契约的共享缓存
（orphan_excluded_dirs，如 SDImageCache、wasilibs）整棵排除，不能因为内部命名空间
碰巧像 Bundle ID 就收进去。归属置信度、手动选择、系统授权和卸载来源必须独立：
孤儿候选不能标成「已入废纸篓」，普通缓存不能因待确认就显示「需系统授权」。
共享目录约束同时覆盖孤儿和按应用扫描，必须在父子去重前执行。权限不足的普通
安全路径可提权，但身份、占用和活库保护不能绕过。回归与逐条证据见同一 Note。

---

## P32 应用缓存靠内容签名认

Note: `2026-10-05-app-cache-content-signatures.md`
Paths: `internal/core/chromium.go`, `internal/core/scan_providers.go`, `rules/chromium.toml`

应用名只决定归类；Profile 本体、旧版本当前版、空目录都有硬规矩。

---

## P33 活库闸门要留「崩溃残留」可证伪通道

Note: `2026-10-05-live-database-crash-leftover-channel.md`
Paths: `internal/cleaner/database_guard.go`

伴随文件存在 ≠ 有活连接。

---

## P34 首次窗口绘制前不能同步生成清理目标

Note: `2026-10-28-first-frame-scan-boundary.md`
Paths: `internal/app/root.go`

窗口级回调不能调用需要当前视图的 `request_animation_frame()`。

---

## P35 Windows Temp 的 contents 不能按树删除范围复核

Note: `2026-10-05-protected-temp-contents-scope.md`
Paths: `internal/cleaner/safety.go`, `internal/core/rule_paths.go`, `internal/rules/rule_bundle.go`

- **根因**：目录本身受保护被误作内容范围禁止；旧提供者能列出 Temp，但计划/cleaner 拒绝，规则迁移还会丢失目标。
- **防护**：扫描、计划与内容删除复用 core safety 的 is_contents_protected。Windows Temp 根保留、子项继续逐个防护；树删除、系统子树、驱动器根、白名单和会话保护仍拒绝。不得用虚拟子路径探测或跳过 safety 替代范围判定。
- **根归属**：user_temp 仅来自可信前台用户；未知就跳过，不能回退进程账户。点目标仅支持 user_temp contents 无变量，其他骨架根与盘符逃逸拒绝。
- **测试**：`contents_scope_preserves_self_banned_roots_and_keeps_subtree_protection`、`contents_scope_still_protects_whitelist_and_managed_worktrees`、`system_rules_keep_temp_scope_and_unknown_user_root_never_falls_back`。

---

## P36 规则 TOML 里被注释吞掉的表头会报成无关表的重复键

Note: `2026-10-05-declarative-path-templates.md`
Paths: `rules/fixtures/manifest-layout-extra.toml`

- **症状**：改完 `rules/*.toml` 后 build script 直接 panic，报的是完全没动过的表，例如
  `parse rule TOML: duplicate key 'path' in table 'catalogs.vscode_family'`；照这个位置去找，代码里根本没有重复键。
- **根因**：删/改注释时把空行一起删掉，`# 说明…` 和后面的 `[[entries]]` 挤在同一行，表头整行变成注释，
  后面的键全部落进上一个表，于是报错点在无关位置。
- **防护**：注释块与表头之间保留空行；任何规则改动后跑 `cargo run --example rules -- check`，
  整包校验会把这类错误变成显式失败。模板与选择器边界另有回归覆盖：`path_templates_stay_declarative_and_bounded`。
- **禁止回退**：不要为了让 check 通过去改无关表；不要放宽 `directories` / `version_layouts` 校验。

---

## P37 残留清理删每个条目前必须复核扫描期身份

Note: `2026-10-05-windows-residual-identity-gate.md`
Paths: `internal/residuals/apps_residual_clean_windows_policy.go`, `internal/residuals/apps_residual_clean_macos.go`, `internal/core/plan.go`

- **症状**：残留清理里，扫描后被换掉的目标（同名不同物）被当成原残留删掉。用户看到的是「清理完成」，实际把窗口期内活应用重建的配置/登录态送进了回收站。
- **根因**：macOS `clean_residuals` 在 `dispose` 前有 `item.identity.recheck(path)` 闸门，Windows `clean_residuals` 从 pending-reboot 检查直接走到 `dispose`。两边都「看起来完整」，编译和测试都过，不对称因此长期没暴露。批次级 `validate_discovered_residual_clean` 只在清理前整批跑一次、且是 Windows 发现式专属，替代不了逐项、删除前的复核。
- **防护**：Windows `clean_residuals` 的 `File`/`Directory` 分支在 `dispose` 前要求 `item.identity.is_some_and(|identity| identity.recheck(path))`；失败记 `CleanResult::Failed` 并跳过，身份缺失同样拒绝（fail closed），**绝不回退裸删**。与 macOS 共用同一道闸门。
- **测试**：`residual_cleanup_rejects_path_replaced_after_scan`（Windows 与 macOS 各一份）。红跑证据 `docs/agent-notes-evidence/2026-10-05-windows-residual-identity-red.log`（撤闸门 → 失败），恢复后 `...-green.log`。
- **禁止回退**：不要为了「能删掉」去掉身份复核或改成只在文件缺失时跳过；不要把批次级快照检查当作逐项复核的替代。

---

## P38 开发资产的清单只能来自生态自己，按目录列出来的条目只能展示

Note: `2026-10-06-dev-asset-inventory-authority.md`
Paths: `internal/core/dev_env_remove.go`, `internal/core/dev_env_inventory.go`, `internal/core/dev_env_discovery.go`

- **症状**：开发环境页把 `node_modules` 的每个直接子目录都列成一个「用户装的全局包」。
  本机实测 bun 的清单声明 3 个全局包，目录里躺着 132 个目录——另外 129 个是那 3 个的
  传递依赖，全部以同等样貌出现在列表里，且看起来一样可删。删掉 `@babel/parser`
  会打断依赖它的工具，而用户不知道它是谁装的。同类错误还包括：`~/.conda` 被当成
  conda 安装根，凭空多出一个名叫 base 的假环境；Windows 上取
  `user_cache_dir().parent()` 得到 `AppData`，探的是 `AppData\miniconda3` 而不是
  `%LOCALAPPDATA%\miniconda3`。
- **根因**：目录结构不携带「谁装的」这一信息。传递依赖与用户显式安装的包在
  `node_modules` 里没有任何可靠区别；生态早就把答案写在自己的清单里
  （`node_modules` 旁边的 `package.json` 的 `dependencies`、`conda info --json` 的
  `envs` 与 `root_prefix`、`pipx list --json`），我们却去数目录。
- **防护**：清单只有两级来源，条目自己带着这个事实（`core::dev_env::AssetSource`）：
  `Tool` = 生态自己声明的，`Layout` = 命令与声明都拿不到时的降级扫描。只有 `Tool`
  来源的条目进移除通道（`remove::channel_for` 是「哪个生态能删」的唯一名单，界面用的
  `can_remove` 与执行用的 `PreparedRemoval` 都从它取）。解析只有一份，在
  `core::dev_env::inventory`，发现层与移除层共用——两份解析会给出「界面上有这个包、
  点删除却说不存在」。base 环境由 conda 报的 `root_prefix` 认定，不猜安装根。
  清单回退到 mamba 时必须冻结并执行 mamba，不得又调用 conda；
  `review_mamba_inventory_freezes_mamba_executor` 锁定此行为。
  生态写在自己安装目录里的**登记文件**也算生态声明，不算「按目录列」：pip 的
  `*.dist-info`（PEP 376）与 venv 的 `pyvenv.cfg`（PEP 405）是这两个生态自己写的
  账本，枚举它们与跑命令读清单是同一权威（见
  `core::dev_env::python::pip_packages` 的文档）。
- **测试**：`a_transitive_dependency_is_not_mistaken_for_an_installed_package`、
  `bun_items_are_never_removable_even_when_its_manifest_declares_them`、
  `without_a_manifest_the_listing_falls_back_to_the_directory`、
  `dot_conda_directory_is_never_listed_as_an_environment`、
  `a_layout_sourced_item_has_no_removal_channel`。红跑证据
  `docs/agent-notes-evidence/2026-10-06-dev-asset-inventory-authority-red.log`。
- **禁止回退**：不要把「按目录列」当成等价实现加回来（包括「按目录列但灰掉」——
  灰掉同样需要自己反推依赖图）；不要让 `Layout` 来源的条目获得移除入口（venv 例外：
  它的凭据是 `pyvenv.cfg` 本身，预检重验，见 `remove::Channel::VenvDirectory`）；不要在
  `discovery` 与 `remove` 里各写一份清单解析；`dependencies` 键不存在时不得当作
  「一个都没装」，退回按目录列并降为 `Layout`；不要把「读 `*.dist-info` /
  `pyvenv.cfg` 登记」与「按目录猜安装」混为一谈——前者是读生态的账本，后者才是
  这条禁止的。

---

## P39 目录 mtime 不是「最后使用时间」，atime 未经证实

Note: `2026-10-06-dev-asset-inventory-authority.md`
Paths: `internal/core/dev_env.go`, `internal/core/dev_env_discovery.go`, `internal/ui/dev_env_page_i18n.go`

- **症状**：一个天天在用的 conda 环境，界面显示「3 个月前」；用户据此认为它闲置并
  删掉。反过来，一个装完就没碰过的环境因为刚装过依赖而显示「今天」。既有的
  `core/declutter/large_files.rs` 已经把 mtime 当「最后访问时间」呈现给用户
  （`tr_declutter_col_last_accessed`），是同一处措辞与事实不符。
- **根因**：目录的 mtime 只在**直接子项被增删**时变化，往里写文件不会动它；因此它
  反映「最后一次装/卸」，不反映「最后一次用」。atime 在本仓库完全没有验证过，而且
  Windows 默认不更新最后访问时间（NTFS 的 LastAccessUpdate 策略）——拿它当使用时间
  等于在没有依据的地方给一个数字。
- **防护**：`core::dev_env::TimedEvidence` 把时间点与来源绑在一起
  （`TimestampSource`：conda 事务记录 / 包的 `package.json` / 工具元数据 / 目录项），
  界面按来源措辞并显示依据，列名是「最后变更」而不是「最近使用」。时间**不参与
  预选**、不参与任何删除判定。没有依据时显示「无记录」，不拿别的字段凑。
- **测试**：`timestamps_only_come_from_tool_authored_sources`、
  `inspect_conda_meta_reads_version_count_and_transaction_time`、
  `a_read_error_is_not_absence`（读失败同样不是证据）。
- **禁止回退**：不要用 `atime` 判定闲置；不要把目录 mtime 写成「最后使用」；不要给
  `minimum_age` 之类的阈值配上自动勾选；不要删掉 `TimestampSource` 只留一个裸时间戳。

---

## P40 Windows 工具链命令要先做 PATHEXT 解析，`Command::new("npm")` 找不到 `.cmd` 垫片

Note: `2026-10-06-windows-tool-shim-launch.md`
Paths: `internal/platform/command_windows.go`, `internal/core/proc.go`

- **症状**：`npm` 明明在 PATH 上，开发环境页的 npm 通道却是空的；`uv`、`node` 这类有真
  `.exe` 的命令一切正常，所以看起来像「有些生态认得出来、有些认不出」。同一个缺陷让
  `npm uninstall --global` 也跑不起来——界面给了移除入口也只会永远拒绝。
- **根因**：`CreateProcess` **不查 `PATHEXT`**，只找名字与 `name.exe`。npm 在 Windows 上
  装出来的是 `npm`、`npm.cmd`、`npm.ps1`，没有 `npm.exe`，所以启动失败、返回 `None`，
  而失败没有报错，只表现成「这个生态什么都查不到」。pnpm（`pnpm.CMD`）、pipx 同理。
- **防护**：`platform::tool_command` 是工具链命令的唯一入口（`core::proc::run_tool_with_timeout`），
  内部先经 `resolve_tool_program` 按 `PATH` × `PATHEXT` 解析，顺序交给 `PATHEXT`。
  `.cmd` / `.bat` 显式经 `cmd.exe /d /s /c` 启动：实测 `CreateProcess` 的隐式批处理处理
  也能跑，但只有显式路径给得了 `/d`（关掉注册表 `AutoRun`，那是别人写的代码）。两条路
  cmd 都会重新解析参数，所以含 `" & | < > ^ % !` 的参数一律拒绝而不是转义。
  完整命令用 `raw_arg` 和 `/s /c` 最外层引号，不得再用 `.arg(line)` 触发 CRT
  转义；`review_shim_preserves_spaces_and_trailing_backslash` 真实执行带空格脚本，
  锁定空格、尾反斜杠与空参数的传递。
- **测试**：`a_command_that_only_exists_as_a_shim_is_still_found`、
  `pathext_order_decides_which_candidate_wins`、
  `a_name_that_already_has_an_extension_is_not_extended_again`、
  `a_script_shim_is_launched_through_cmd`、`an_argument_with_cmd_metacharacters_is_refused`。
  红跑证据 `docs/agent-notes-evidence/2026-10-06-windows-tool-shim-red.log`（退回
  `CreateProcess` 的解析规则后 npm 通道 0 条）。
- **禁止回退**：不要把工具链命令改回 `Command::new(name)` 或 `run_with_timeout`；
  不要为 `.cmd` 开特例而让两条解析规则并存；不要在 `cmd_line` 里改成「转义元字符」
  放行；新增工具链生态时必须走 `run_tool_with_timeout`（传 runner 时直接用函数本身，
  不要包一层闭包——本轮就出现过探针包了旧 runner 从而看到假象）。

---

## P41 Python 有两个包目录，界面必须分开报，数量才对得上 `pip list`

Note: `2026-10-07-python-two-package-directories.md`
Paths: `internal/core/dev_env_python.go`

- **症状**：开发环境页的 Python 那组显示「1 个包」，同一台机器上 `pip list` 报 145 个；
  用户看到的是「明明装了东西，界面说没有」。
- **根因**：一个解释器有**两个**包目录——自带的 `Lib/site-packages` 与用户级
  `site.getusersitepackages()`。微软商店版 / 系统 Python 的安装目录只读，用户
  `pip install` 的东西只可能落在用户级目录，于是两个目录的份额极端不均（本机
  1 : 144）。模型只认一个目录，就量到了那个几乎空的安装目录。
  同一轮还有一个坑：`site.getsitepackages()` 返回**列表**，商店版上它的第 0 个
  元素是 prefix（整个安装目录），照 `[0]` 取会把几百 MB 的安装目录算成包的体积。
- **防护**：`core/dev_env/python` 的 `InterpreterFacts` 同时持有两个目录，
  `interpreter_rows` 对每个存在的目录出一行并标出 `SiteScope`；包数量本地数
  `*.dist-info` 而不是跑子进程枚举发行版；包目录一律从
  `sysconfig.get_paths()["purelib"]` 与 `site.getusersitepackages()` 取，列表形态
  一律不认（留空，不取 `[0]`）。
- **测试**：`one_row_per_package_directory_so_the_count_matches_pip_list`、
  `probe_reads_version_prefix_and_both_package_dirs`、
  `an_array_shaped_package_dir_is_rejected_rather_than_indexed`。红跑证据
  `docs/agent-notes-evidence/2026-10-07-python-two-site-rows-red.log`。
- **禁止回退**：不要把两个目录合并成一行或只报其中一个；不要把 `site.getsitepackages()`
  的第 0 个元素当包目录。移除入口的划分在 2026-10-07 之后收窄为：**安装级行整行
  只读**（`site-packages` 是解释器的一部分，且商店版在文件系统层就不可写，
  `core/safety.rs` 也不保护 `C:\Program Files` 之下的子目录）；用户级行与 venv 行
  本身仍不是删除单位，但可展开，行内的 pip 包条目逐个走 `python -m pip uninstall`
  卸载，venv 整体以 `pyvenv.cfg` 为凭删除（见
  `2026-10-07-pip-package-and-venv-removal.md`）。不要让安装级行或「整目录删除
  site-packages」回来。

---

## P42 开发环境的体积测算每个文件要两次元数据调用，别把它改回单线程

Note: `2026-10-07-dev-asset-measurement-parallelism.md`
Paths: `internal/core/dev_env_storage.go`, `internal/platform/dev_env_storage_windows.go`

- **症状**：开发环境页一次扫描要十几秒到半分钟，界面只有一个转圈，用户以为卡死。
- **根因**：唯一走遍每个文件的一步是体积测算，而它每个文件至少两次元数据级系统
  调用：遍历一次（`read_dir` + `symlink_metadata`）、取硬链接数再一次
  （Windows 上必须 `CreateFileW` + `GetFileInformationByHandle`——`WIN32_FIND_DATA`
  里没有链接数字段）。本机实测每次约 300µs，4 万个文件顺序执行就是二十多秒。
  慢的不是某个调用写错了，是调用次数。
- **防护**：遍历与句柄两段都并行（`core/dev_env/storage` 里 rayon 递归 + `par_iter`），
  跨目录去重仍顺序做；`per_dir` 与入参顺序对齐（调用方按位置贴回体积）；
  Python 解释器只量包目录，不量整个安装目录。
- **测试**：`per_dir_sizes_stay_aligned_with_the_input_order`、
  `test_measure_real_dir_and_hardlink`（硬链接语义不变）。计时证据
  `docs/agent-notes-evidence/2026-10-07-devenv-scan-performance-green.log`。
- **禁止回退**：不要把这段改回单线程循环，不要为每个文件再加元数据调用，不要
  把「独占可释放」换成不查链接数的近似值（conda 的 pkgs 缓存与环境、pnpm / uv
  的 store 与安装之间都是硬链接，近似值会系统性高估可释放量）。改动前后都跑一次
  `live_probe_lists_the_assets_on_this_machine` 的计时输出对比。

---

## P43 Windows 非空目录不能触发整树 ACL 恢复与重复删除

Note: `2026-10-07-windows-delete-retry-stall.md`
Paths: `internal/cleaner/cleaner_files.go`, `internal/platform/fileops_windows.go`, `internal/core/cleaner_targets.go`

- **症状**：永久删除接近完成后长时间停顿，已有占用失败；停止后还会重扫剩余目标。
- **根因**：锁住叶子使祖先目录非空，每层无条件修复整树 ACL 并重试子树，失败与遍历次数随深度倍增；权限工具无超时。
- **防护**：叶子与目录出口仅在 AccessDenied 时修复当前节点或未受保护的父节点，工具等待有界；取消后不再启动剩余目标称重。决策与测试绑定见 Note。
- **禁止回退**：不能以 error 145/32 触发权限恢复，不能恢复递归 `/r`、`/t`、继承授权或祖先重试整棵失败子树，不能以脱离后台线程冒充中止 ACL 修改。

---

## P44 未登记应用清理后的列表完成判定不能只认残留来源标签

Note: `2026-10-07-discovered-cleanup-list-completion.md`
Paths: `internal/app/residuals.go`, `internal/app/apps.go`, `internal/residuals/apps_residuals.go`

- **症状**：Magpie 文件清理记录没有失败，程序文件与快捷方式确实消失，软件列表仍显示旧条目。Go 移植（2026-10-24）漏了残留清理后的完成判定调用点，Windows 右键「移除」后同样留着旧行，直到 2026-11-28 补回。
- **根因**：旧列表完成判定只认 `InstallDir` / `UninstallEntry` 标签；范围去重或重新扫描缺失文件后，标签不能代表原先发现的程序是否仍在。Go 版把 `DiscoveredProgramFilesAbsent` 等函数抄了过来，`requestResidualClean` 却没有调用。
- **防护**：`requestResidualClean` 清理并复核后，未登记应用用 `DiscoveredProgramFilesAbsent` 逐个核验原发现证据的非空 `ProgramPaths`，只认不存在；已登记应用用 `AppGoneAfterResidualClean`；任一所选项仍在（`FollowUpResidualClean` 的重试项非空）都保留这一行，通过才 `dropAppFromList`。
- **测试**：`TestResidualCleanDropsTheRowOnlyWhenTheProgramIsGone`（三个反例：伴随文件仍在、所选项删失败、只清缓存）；红绿证据见 Note。
- **禁止回退**：不能把清理返回成功直接当成应用消失，不能凭残留来源标签替代程序路径核验，不能扩大到 exe 的父目录树删除，不能放宽身份或路径保护；不能把这三个函数当死代码删掉。

---

## P45 venv 整树删除必须逐节点保护并绑定扫描期目录身份

Note: `2026-10-07-pip-package-and-venv-removal.md`
Paths: `internal/core/dev_env_remove.go`, `internal/cleaner/cleaner_files.go`

- **症状**：父目录不受保护，但白名单子目录被删；根 Junction 的目标文件被删；同名 cfg 的重建环境被旧扫描结果删掉。
- **根因**：局部递归只检查根保护，read_dir 穿透根重定向，cfg 存在不能证明对象没被替换。
- **防护**：复用 cleaner::delete_tree 的逐节点 safety，发现与删除前复核稳定身份并拒绝根/祖先 symlink 或 reparse。身份未知拒绝，原地内容变动不算替换。
- **测试**：review_venv_preserves_protected_children、review_venv_replaced_after_scan_is_refused、review_venv_junction_root_and_ancestor_are_refused，红绿证据见 Note。
- **禁止回退**：不能写第二条不查 safety 的递归删除，不能用 cfg/mtime 代替稳定对象身份，不能先 canonicalize 待删链接再授权目标树。

---

## P46 命令超时必须终止进程树，输出管道也受同一截止时间约束

Note: `2026-10-07-command-process-tree-deadline.md`
Paths: `internal/platform/command.go`, `internal/platform/process_tree_windows.go`, `internal/platform/process_tree_posix.go`

- **症状**：cmd 被杀后真实工具仍继续卸载；读取线程 join 等后代管道，超时实际无限等待。
- **根因**：仅 kill 直接子进程，父退出后无期限 read_to_end。
- **防护**：Windows 挂起启动、入 Job 后恢复，结束关闭 Job；Unix 新进程组。输出非阻塞轮询，父退出与两个 EOF 均受截止时间限制。
- **测试**：review_timeout_kills_shim_descendants_and_closes_pipes、review_exited_parent_does_not_bypass_the_pipe_deadline，含实际后代启动与延迟写入回执。
- **禁止回退**：不能退回只杀 cmd、普通启动后再挂 Job、无限 join 或脱离修改线程冒充取消。

---

## P47 日期记录不能拿 CI 所在时区的今天判断未来

Note: `2026-10-07-note-date-timezone.md`
Paths: `tools/regression-notes/tests/test_date_timezone.py`, `tools/regression-notes/scripts/verify-notes.py`

- **症状**：台北当天写的 note，本地验证通过，UTC runner 报 filename date cannot be in the future。
- **根因**：文件名和 Archived 只有日期，没有时区；runner 的 date.today() 比作者落后一天。
- **防护**：两个未来日期检查共用 UTC+14 的当前民用日期；日期无效、归档早于记录和全球仍未到达的日期继续拒绝。回归测试冻结 UTC 时间覆盖这些边界。
- **禁止回退**：不能改回本地 date.today()，不能无条件允许明天、删掉未来检查，或把合法 note 改成昨天来绕过 CI。

---

## P48 Windows Deny Delete 也可能阻断目录枚举

Note: `2026-10-07-deny-acl-directory-enumeration.md`
Paths: `internal/cleaner/cleaner_files.go`, `internal/platform/fileops_windows.go`

- **症状**：直接拆 ACL 能删目录，但 cleaner 清理仍失败，子文件完整保留。
- **根因**：目录 metadata 成功而 read_dir 返回 error 5，原枚举失败出口先于删除阶段的 ACL 恢复。
- **防护**：安全与链接检查后，枚举只在 AccessDenied 时修复当前节点并重试一次；其他错误不改权限，失败继续拒绝。非提权回归以自有夹具锁定枚举分支，提权 CI 锁端到端删除。
- **禁止回退**：不能把枚举失败当空目录，不能恢复整树 ACL 或祖先重扫，不能跳过子项保护，也不能靠忽略提权测试维持 CI 绿。

---

## P49 输入法安装目录与显示名不能代替官方卸载和数据身份

Note: `2026-10-09-qingjian-input-method-uninstall.md`
Paths: `internal/platform/apps_inventory_macos.go`, `internal/residuals/apps_script_uninstall.go`, `rules/residual-macos.toml`, `rules/residual-windows.toml`

- **症状**：青简在 macOS 软件列表缺失；Windows 官方卸载后 Qingjian 数据与日志不出现在残留列表。
- **根因**：输入法住在两处 Input Methods；官方卸载是脚本。Windows 显示名「青简」与英文数据目录不同，且触发短名称限制。
- **防护**：发现与安装存活复核都包含输入法根；官方脚本仅限已审查摘要和明确身份/位置，校验两份安装、冻结脚本字节、保留用户 HOME、不传 purge，并复核本体消失。Windows 别名需完整卸载登记身份，数据不默认勾选。
- **禁止回退**：不能仅凭 uninstall.sh 文件名执行；不能失败后退回删本体；不能降低全局短名称门槛或把安装目录名当数据归属。提权不能使用 root HOME，退出 0 不能代替卸载完成。

---

## P50 内部 GUI 卸载不能当成删本体，官方卸载的数据删除先于残留选择

Note: `2026-10-09-reviewed-script-uninstall.md`
Paths: `internal/residuals/apps_uninstall_policy.go`, `internal/residuals/apps_script_uninstall.go`, `rules/residual-macos.toml`, `rules/residual-windows.toml`

- **症状**：水杉设置应用或输入法本体被单独删除，系统输入源留下，或设置应用再次安装输入法；Windows 数据在残留确认前已被官方卸载器删除。
- **根因**：内部 GUI 动作不是外部命令；程序退出、本体删除和卸载全部关联产物并不等价。残留勾选只控制我们自己的清理。
- **防护**：内部 GUI 身份由明确配置阻止直接删除并给出官方引导；官方卸载的数据影响在确认前提示。共享脚本执行器只接受审查过的身份、摘要、参数与删除范围，逐份验证完成。
- **身份模型**：macOS 枚举的普通 bundle 使用 `Hkcu`，不能误当成 `Unregistered`。回归必须先断言真实解析身份命中引导；只断言卸载返回错误，会被沙箱拒删掩盖。
- **禁止回退**：不能自动启动可能重装输入法的设置应用，不能用厂商或 Bundle ID 前缀跨 edition 匹配，不能把没有数据警告当成官方卸载器保证保留数据。

---

## P51 进程搜索浮层的可见性不能由查询是否为空决定

Note: `2026-10-11-status-search-popover-lifecycle.md`
Paths: `internal/ui/status_page_search.go`

- **症状**：输入 `mem` / `ms` 后搜索建议突然消失；点击外部非焦点控件后帮助仍停留。
- **根因**：查询类型混入可见性判定；非焦点控件的鼠标点击不会自动让输入框失焦。
- **防护与测试**：焦点和显式关闭控制生命周期，输入仅筛选建议；决策、deferred 点击边界与回归测试见 Note。
- **禁止回退**：不能恢复“普通非空查询自动关闭”；不能把 deferred 浮层内的建议点击当作外部点击；不能把任何冒号都当端口查询（用户查询也有冒号）。

---

## P52 搜索候选的键盘选择必须跟渲染列表一致

Note: `2026-10-11-status-popover-keyboard-navigation.md`
Paths: `internal/ui/status_page_search.go`

- **症状**：popover 中的候选只能点击，方向键不能切换，Enter 不能选择。
- **防护与测试**：共享候选来源，以稳定行身份保存选中项，上下循环并滚动端口列表；回归绑定与红绿证据见 Note。
- **禁止回退**：不能另建一份键盘候选目录；不能在筛选后保留越界索引；不能抢走 IME 组合输入的方向键和 Enter，也不能把焦点移出搜索框来选择建议。

---

## P53 浮层必须隔离后层鼠标命中，不能只停止事件冒泡

Note: `2026-10-11-popover-mouse-isolation.md`
Paths: `internal/ui/status_page_search.go`

- **症状**：鼠标停在 popover 内时，后层表格仍触发 hover。
- **防护与测试**：通用 surface 使用 GPUI `occlude()`，统一鼠标与滚轮边界；实际命中测试和红绿证据见 Note。
- **禁止回退**：不能用 `stop_propagation()` 代替命中隔离；不能阻断浮层自身滚动或吞掉外部目的控件点击。

---

## P54 搜索条件补全不能替用户填写阈值

Note: `2026-10-11-search-threshold-completion.md`
Paths: `internal/ui/status_page_search.go`, `internal/core/status.go`

- **症状**：输入 mem 时接受候选直接变成 mem > 1 GB；紧凑比较符缺少建议，内存默认单位不明确。
- **防护与测试**：补全字段和比较符，数值由用户填写；说明默认 MB，解析与回归见 Note。
- **禁止回退**：不能把固定示例当作补全值，不能覆盖已填写的数值，不能移除无单位 MB 或把阈值解析复制到 UI。

---

## P56 macOS 端口/线程枚举必须走 libproc，空表 stub 让 `:port` 搜索静默失效

Note: `2026-10-12-macos-process-ports-map.md`
Paths: `internal/platform/process_status_darwin.go`

- **症状**：状态监控页进程搜索输入 `:3000` 在 macOS 上永远检索不到占用端口的进程，线程数列恒为 1；Windows 同一语法正常。没有任何报错，看起来像「没有进程占用」。
- **根因**：`process_ports_map` / `process_threads_map` 的平台契约是「返回 HashMap」，旧 macOS 实现是返回空表的占位 stub——类型满足契约，UI 层无从分辨「没权限/没数据」和「根本没实现」。
- **防护**：
  - [`process_ports_map`](../src/platform/macos/status.rs) 用 libproc 枚举：`proc_listallpids` → `proc_pidinfo(PROC_PIDLISTFDS)` → `proc_pidfdinfo(PROC_PIDFDSOCKETINFO)` 取 `insi_lport`；`process_threads_map` 用 `proc_pidinfo(PROC_PIDTASKINFO)`。
  - `socket_fdinfo` 的手工镜像结构由 `const` 断言钉死尺寸与关键偏移（SDK 实测 792B、`insi_lport`@268），ABI 变动会编不过。
  - 测试：`process_ports_map_lists_own_listener`、`process_threads_map_counts_own_threads`（本进程自证，不需要外部进程配合）。
- **改这两处或 `ProcInfo.ports`/`threads` 的消费方时**：
  - 禁止退回「返回空 HashMap」的写法——任何「不支持」也要靠空字段语义区分，不能拿类型满足当实现完成。
  - `insi_lport` 是网络序 int，截 16 位后必须 `u16::from_be`，直接 `as u16` 会得到字节序反掉的端口。
  - 非本用户进程 `proc_pidfdinfo` 返回 EPERM 是常态（同 lsof 无特权口径），跳过即可，不要当成「枚举失败」整体返回空。

---

## P57 「强制退出」不能复用发 SIGTERM 的通道，SIGTERM 可被目标忽略

Note: `2026-10-12-macos-force-terminate-sigkill.md`
Paths: `internal/platform/process_status_darwin.go`, `internal/platform/process_status_windows.go`, `internal/app/status.go`

- **症状**：进程详情里「退出」和「强制退出」对同一个 python 服务都点了没反应，两个按钮表现完全一致。
- **根因**：`force_kill_process` 与 `kill_process` 共用 `terminate_process`，macOS 侧只发 `SIGTERM`。SIGTERM 是协作信号，目标注册 handler 或直接 `trap '' TERM` 就免疫；「强制退出」语义上必须是 SIGKILL，但契约里根本没有强杀入口，UI 层无从选择。
- **防护**：
  - 平台契约新增 [`force_terminate_process`](../src/platform/macos/status.rs)：`ensure_same_process` 共享 uniqueid 身份闸门后发 `SIGKILL`；Windows 侧委托 `TerminateProcess`（本来即强杀）。
  - `ui/actions/status.rs` 的 `force_kill_process` 走 `force_terminate_process`，「退出」仍走 `SIGTERM`。
  - 测试：`force_terminate_kills_process_that_ignores_sigterm`（`trap '' TERM` 的子进程，SIGTERM 投递后仍存活，SIGKILL 后 `status.signal()==9`）。
- **改结束进程链路时**：
  - 禁止把 `force_kill_process` 改回 `terminate_process` 或任何「复用同一条信号」的写法。
  - 新增平台实现时 Windows 侧委托 `terminate_process` 是允许的（无信号语义差异），macOS/Unix 侧必须发 `SIGKILL`。
  - 强杀前的 uniqueid 双复核不能省（macOS 无 pidfd，TOCTOU 只能靠它收窄）。

---

## P60 Spotlight 的单个缺失 ID 先精确补查，未知身份仍整轮拒绝

Note: `2026-10-14-spotlight-bundle-id-fallback.md`
Paths: `internal/platform/apps_inventory_macos.go`

- **症状**：索引正常但一个真实应用的 mdls ID 为 (null)，整轮孤儿残留扫描不可用。
- **根因**：将索引字段缺失直接当成应用身份无法读取，漏掉其可读 Info.plist。
- **防护与测试**：按路径配对缺项并有界读取对应 plist；恢复和未知拒绝测试见 Note。
- **禁止回退**：不能跳过未知应用返回部分 ID，不能放宽 P31；返回个数不匹配或补查失败仍拒绝。

---

## P62 增量索引不能每改一个文件就清空整张目录查找缓存

Note: `2026-10-15-index-batch-directory-cache.md`
Paths: `internal/diskindex/disk_tree.go`

- **症状**：启动或扫描长时间转圈；现场 2 万余文件变更的就地处理耗时 117 秒，后续千余目录重扫仅 1.19 秒。
- **根因**：每次更新、移除或追加节点都清空全局子名缓存，下一条路径查找反复重建宽目录索引；已有文件还被无谓地替换成新节点。
- **防护与测试**：文件元数据原槽更新；墓碑命中复核并按名字修复；追加只维护父目录。缓存复用、同名别名、递归替换回归与批量计时证据由 Note 单点维护。
- **禁止回退**：不能在逐文件热路径恢复全表失效，也不能用删除有效性检查换性能；不能只把全表失效缩成“每次清父目录”后就声称同目录批量变更已解决。计时门槛不能替代确定性的缓存复用和正确性断言。

---

## P63 托盘浮窗不能在自己的事件回调里再次更新自身窗口

Note: `2026-10-15-tray-popover-render-lifecycle.md`
Paths: `internal/app/tray.go`, `internal/ui/tray_popover.go`

- **症状**：关闭按钮无效；主窗口被旧浮窗遮挡；底部按钮被固定高度裁掉。
- **根因**：GPUI 分发中当前窗口暂时不在窗口表，再次 WindowHandle.update 返回 window not found；holder 已取走却没关窗。内容区没有高度和滚动约束。
- **防护与测试**：窗口切换回调整体 defer；固定顶栏、硬件区、底栏，磁盘与账户受限滚动。多卷中英文测试必须检查 CPU / 内存仍在首屏，而不能只检查底栏。真实鼠标分发与布局红绿证据见 Note；耗时采样交给后台 executor。
- **禁止回退**：不能在事件内部再次更新当前窗口，不能忽略关闭失败后丢掉 handle；不能拿延时替代后台执行，不能只增加高度掩盖内容溢出。启动 / Dock reopen 的裸 App 没有自动效果周期，程序化切窗要通过前台任务进入 update，不能只排 defer 等待下一次窗口事件。
- **主窗口生命周期**：Cmd-W / Alt-F4 只关闭窗口，Quit 才退出；macOS 主窗口关闭后 Accessory、重开前 Regular。Windows GPUI 的最后一个受管窗口关闭会退出消息循环，托盘成功注册后必须保留隐藏控制窗口，不能误认为自建托盘 HWND 就能阻止退出。

---

## P64 空间透镜必须轻量轮询，APFS 根快照不能重复显示容器容量

Note: `2026-10-15-tray-live-overview.md`
Paths: `internal/core/tray_status.go`, `internal/platform/volume_group.go`, `internal/app/tray.go`

- **症状**：浮窗读数一直不变、首批数据迟到；Recovery 与 Macintosh HD 显示同一份容量；打开主界面与扫描入口行为重叠。
- **根因**：一次性全量状态采样串行等待目录统计；根快照设备只剥一层后缀；窗口构建和引导关闭隐式启动扫描。
- **防护与测试**：轻量持久采样器、独立账户读取、窗口存活检查、显式扫描入口、设备身份归组；定时与关闭、引导关闭、无进程表、APFS 快照的测试和红绿证据见 Note。
- **禁止回退**：不能每拍重建差值采样器；不能在托盘读数中恢复全系统进程/端口或主目录遍历；不能仅在贴回结果时检查实体；不能按容量相等去重；不能把打开窗口重新接成自动扫描；FDA 引导和权限检查未完成时不能开始扫描或卸载监视，关闭引导/不再提醒不等于授权；真正授权后补扫不得因忙碌丢失，权限提示不能修改扫描任务代次。

---

## P65 孤儿扫描覆盖不等于卸载前覆盖，brew cleanup 不会注销应用安装记录

Note: `2026-10-16-webkit-homebrew-uninstall.md`
Paths: `internal/residuals/apps_cask_uninstall.go`, `internal/residuals/cask.go`, `internal/residuals/apps_residual_scan_macos.go`, `rules/residual-macos.toml`

- **症状**：Ghostty 卸载后仍留下 `~/Library/WebKit/com.mitchellh.ghostty`；直接删除应用本体也留下 Homebrew cask 记录。
- **根因**：WebKit 只在孤儿扫描表，按应用扫描使用另一张表；通用 Homebrew cleanup 只清缓存和旧版本，不能代替 cask uninstall。
- **防护与测试**：按应用的 WebKit 精确 Bundle ID 匹配、Homebrew receipt 记录的 app target 归属、失败禁止裸删回退，以及本体和登记双重完成核验，见 Note。
- **禁止回退**：不能用应用名猜 cask、用家族前缀扩大 WebKit 所有权、直接删 Caskroom、加 `--zap` 提前清用户数据，或在命令失败/未知时退回废纸篓；一个 cask 包含多个独立 App 时不能从单选卸载连带移除。

---

## P66 全局工具和应用内置依赖不能因目录名像构建产物就整目录清理

Note: `2026-10-20-build-installation-boundary.md`
Paths: `internal/cleaner/safety.go`, `internal/core/devscan.go`

- **症状**：nvm 的全局 node_modules（含 npm 与 CLI）进入构建垃圾列表；正在运行的 OpenCode 使其暂时被占用保护拦下。
- **根因**：只按 node_modules 名字识别，没有区分项目依赖与安装资产；停止占用者后原本不该删除的安装目录就可能被整删。
- **防护与测试**：安装归属由 core safety 判断，三条发现通道共用候选验证；项目清单、环境凭据及 CACHEDIR.TAG 不覆盖安装归属。回归与红绿证据见 Note。
- **禁止回退**：不能只增加 package.json 旁证后就放行全局包，不能递归把未验证依赖树里的子目录当项目，不能用结束进程绕过分类问题；全局工具仍走开发环境的生态卸载通道。

---

## P67 Windows 主窗口在第一帧呈现前不能显示

Note: `2026-10-24-startup-white-window.md`
Paths: `internal/app/run.go`, `internal/app/startup_windows.go`, `internal/ui/theme.go`

- **症状**：启动后先闪一个带标题栏的白窗口，客户区全白，然后主界面才画出来。
- **根因**：`NewWindow` 在第一帧呈现前就 `ShowWindow`。`MyGoWindow` 客户区没有背景刷，表面子窗口盖住客户区且擦除时不填色，DWM 先合成白底。只设 `BackgroundColor` 填不到这块白。
- **防护**：Windows 上先隐藏窗口，用 `DWMWA_CLOAK` 罩住后再显示，让表面能画；`OnReadyToShow`（第一帧已呈现）里 `DwmFlush` 后取消罩。两秒没有第一帧仍显示，避免永远看不见。回归与红绿证据见 Note。
- **禁止回退**：不能去掉启动时的 `Hidden` 或 cloak-before-show；不能把 GUI 子系统的提权显示改成 `SW_HIDE`（那会把真窗口一起藏住）；不能只靠背景色认为白闪没了；隐藏着等 `OnReadyToShow` 而不先显示被罩住的窗口，内容窗口可能永远不画。

---

## P68 控制台子系统提权不能弹出标题为 exe 路径的终端窗口

Note: `2026-10-24-elevation-console-window.md`
Paths: `internal/platform/security.go`, `internal/platform/security_windows.go`

- **症状**：`go run` 或以管理员重启时，先闪一个小窗口，标题是 `go-build` 临时 exe 的完整路径，然后主窗口才出现。
- **根因**：程序是控制台子系统。`ShellExecute` 提权的显示值是正常显示，Windows 终端会在进程代码运行前打开这个窗口。
- **防护**：只有控制台子系统（值为 3）提权时用隐藏显示。GUI 子系统保持正常显示。回归见 Note。
- **禁止回退**：不能把控制台提权改回显示值 1；不能让 GUI 子系统也用隐藏显示。

---

## P69 索引发现不能对每个目录打开 CACHEDIR.TAG

Note: `2026-10-24-indexed-cachedir-name.md`
Paths: `internal/core/devscan.go`

- **症状**：提权后的垃圾扫描，MFT 解析只要几秒，发现式扫描却要两分钟。Rust 同样两卷大约 5 秒。
- **根因**：索引通道对每个目录都 `CreateFile` 一次 `CACHEDIR.TAG`。C: 约 53 万个目录、D: 约 22 万个，失败的打开加在一起就是这两分钟。
- **防护**：树上没有这个文件名就不打开。遍历通道没有树，仍然读盘验签名。回归见 Note。
- **禁止回退**：不能为了“树上可能过期”而在索引通道对每个目录打开 `CACHEDIR.TAG`；不能因为文件名在就跳过签名校验。

---

## P70 遍历发现不能对每个目录先做祖先链约束再打开 CACHEDIR.TAG

Note: `2026-10-24-walk-discovery-probes.md`
Paths: `internal/core/devscan.go`, `internal/rules/rule_facts.go`

- **症状**：未提权的垃圾扫描，同一批代码根 Rust 11–14 秒，Go 51–66 秒，结果完全一样（641 条）。
- **根因**：没命中的目录都先对不存在的 `CACHEDIR.TAG` 做 `ConfinedRuleFile`（整条祖先链 Lstat + EvalSymlinks），失败后才打开；每进一层目录还不带缓存地重新约束一次自己；收集和称重全部串行。
- **防护**：先打开，打开成功才约束，并要求句柄与约束后的路径是同一个文件；单根内祖先证据缓存，命中在称重前不带缓存再约束一次；根之间并行，命中共享一份扇出预算称重。回归与红绿证据见 Note。
- **禁止回退**：不能为了“更安全”把顺序改回先约束后打开；不能去掉命中前的无缓存约束；不能让每个并行称重各自开 GOMAXPROCS 个目录协程。

---

## P71 MFT 记录数不能用固定上限判损坏

Note: `2026-10-24-mft-record-cap.md`
Paths: `internal/platform/mft.go`, `internal/platform/mft_scan.go`

- **症状**：记录数超过 1600 万的大 NTFS 卷整卷扫描失败，报 `invalid NTFS MFT metadata`。Rust 正常。
- **根因**：为防损坏的有效长度触发超大预分配，Go 用固定 16M 条判损坏；Rust 读到有效长度和 run 实际字节数中较小的那个为止。
- **防护**：记录数取 `min(有效长度, run 字节数) / 记录大小`，只保留 uint32 上限；`Entries` 按块增长，损坏的 run 在第一块读失败时就停，不会先按声称大小分配。回归见 Note。
- **禁止回退**：不能重新加任何固定记录数上限；不能改回按记录数一次性预分配全部 `Entries`。

---

## P72 增量索引落盘不能再整树校验、整 base 解码

Note: `2026-10-24-override-only-persist.md`
Paths: `internal/diskindex/disk_index_cache_overrides.go`

- **症状**：macOS 索引每次 FSEvents 刷新落盘，200 万节点要 2.85 秒、分配 1.29 GB；Rust 只看 overrides。
- **根因**：映射树的改动只在 `overrides` 和追加节点里，但增量落盘仍然重新 load、再整份读入解码 base、两遍全树 `validateDiskTree`、全树计数；映射树每次 `slot()` 都要解码一个名字。
- **防护**：`persistOverrides` 在全树校验之前运行，只校验和编码改动部分，计数从校验过的 base 头部增量调整；前提（同一 base、覆盖信息有效、delta 不更新、身份未变、父节点向前）任一不确定就走完整路径。两条路径共用 `writeDiskIndexDelta`，测试锁定字节一致。回归见 Note。
- **禁止回退**：不能把 `validateDiskTree` 挪回快路径之前；不能为了“更稳”在快路径里重新读入或解码整个 base；不能让快路径在前提不确定时自行判定失败而不交给完整路径。

---

## P73 发布资产名、包内结构与 Windows 资源不能随构建方式改动

Note: `2026-10-28-release-assets-resources.md`
Paths: `.github/workflows/release.yml`, `cmd/quick-cleaner/rsrc_windows_amd64.syso`, `internal/app/root.go`, `mygo.json`, `tools/winres/main.go`

- **症状**：一旦改名或改包内结构，已安装用户的更新器找不到资产或载荷，静默停在旧版本；exe 少了资源，资源管理器、任务栏和窗口都退回默认图标，版本信息也是空的。
- **根因**：Rust 与 Go 两套更新器都按固定资产名（`quick-cleaner-windows-x86_64.zip`、`quick-cleaner-macos-{universal,aarch64,x86_64}.zip` 及 `.sha256`）和 zip 内的 `quick-cleaner.exe` / `QuickCleaner.app` 认领更新。Go 没有 build.rs，图标、版本信息和清单全靠 `cmd/quick-cleaner/rsrc_windows_amd64.syso`；MyGo 的窗口类加载 ID 为 1 的图标资源。
- **防护**：2026-11-28 起发布由 `go tool mygo build` 构建，应用用 MyGo 内置更新器（`update-<target>.json` + tar.gz）；`.github/workflows/release.yml` 把同一份签名产物再按旧名打包成上面四个 zip 与 `.sha256`（zip 根目录是 `quick-cleaner.exe` / `QuickCleaner.app`），给仍用旧更新器的存量用户当桥接。MyGo 构建 Windows 时使用仓库已有的 `.syso`；`tools/winres` 按 `internal/app` 的 `Version` 生成资源，CI 与 release 都跑 `go run ./tools/winres -check`，release 还校验 tag、`Version` 与 `mygo.json` 的 version 三者一致（`TestMygoConfigVersionMatchesProductVersion`）。测试见 `tools/winres/main_test.go`。
- **禁止回退**：不能删掉旧名 zip 与 `.sha256`、改它们的名字或 zip 内结构；不能改 bundle id 或可执行文件名（`mygo.json` 的 `name` 决定可执行文件名，必须是 `quick-cleaner`）；不能删除或不再生成 `.syso`（否则 MyGo 会换上自带清单，缺 `asInvoker` 与 `longPathAware`）；改版本号后不能跳过 `go run ./tools/winres`，也不能只改 `Version` 不改 `mygo.json`；不能更换 `updates.publicKey`（已安装版本会拒绝所有新更新）。

---

## P74 托盘存在时，退出不能被“关闭即隐藏到托盘”吞掉

Note: `2026-10-24-tray-quit.md`
Paths: `internal/app/run.go`

- **症状**：托盘菜单的“退出”、托盘面板里的退出按钮和 macOS 的 Cmd+Q 全都没反应，进程一直在。
- **根因**：MyGo 的 `App.Quit` 先发 `OnBeforeQuit`，再逐个关闭窗口，任一 `OnClose` 拦截就放弃整个退出；主窗口的 `OnClose` 在托盘存在时总是拦截并隐藏。
- **防护**：`onBeforeQuit` 放行后设 `quitting`，`onMainClose` 只在未退出时隐藏到托盘；有确认框、修改操作或正在安装更新时两处都拒绝并取消（共用 `quitBlocked`）。回归见 Note。
- **禁止回退**：不能去掉 `!r.quitting` 判断；不能改用 `App.Exit` 绕过退出事件；不能只在托盘回调里设标记（Cmd+Q 与 `RoleQuit` 直接调 `App.Quit`）。

---

## P75 加载动画不能在构建视图时读时钟

Note: `2026-10-25-loading-animation-frames.md`
Paths: `internal/ui/indicators.go`

- **症状**：扫描时顶部进度条一顿一顿，MFT 解析期间整段停住约 1.3 秒；鼠标一动它才动。
- **根因**：在构建视图时用 `c.Now()` 算位置不会向 MyGo 请求下一帧，只有鼠标、状态采样或后台结果触发重绘时才挪一下；主线程其实是空闲的。
- **防护**：`internal/ui/indicators.go` 的 `scanBar` / `loadingSpinner` 在 `Draw` 里读 `Painter.Now()` 并调用 `Painter.AnimationFrame()`，只重绘、不重建页面；测试用 `ui.Tester` 断言持续请求帧且画面在变。回归见 Note。
- **禁止回退**：不能在构建函数里用 `c.Now()` 驱动持续动画；不能为了动起来改成每帧 `c.AnimationFrame()` 重建整页；概览环形扫描的圆点也走 `orbitDot`（见 `2026-10-25-overview-orbit-paint-only.md`），同样不能改回 `c.After`；新增加载指示器复用这些函数，不要再用内置 12 辐条 `ui.Spinner`。

---

## P76 状态采样只在状态页可见时运行

Note: `2026-10-25-status-sampling-visible-page.md`
Paths: `internal/app/status.go`

- **症状**：程序常驻托盘或停在别的页面时，仍每 2 秒枚举全部进程、读取硬件并让窗口重绘；点“暂停”也只是不显示。
- **根因**：Go 移植把 Rust“离开状态页即退出”的采样任务改成了常驻循环。
- **防护**：`syncStatusSampling` 按“状态页 + 窗口可见 + 未暂停”维护 `statusWanted`，`runStatusLoop` 不需要时跳过计时，变为需要时立即采样，手动刷新始终采样。回归见 Note。
- **禁止回退**：不能让采样循环无条件按计时执行；不能用“暂停”只丢弃结果代替停止采样；新增使用采样结果的页面要同时更新 `syncStatusSampling` 的条件。

---

## P77 主线程合并扫描结果时不能访问文件系统

Note: `2026-10-25-discovered-merge-off-main.md`
Paths: `internal/app/junk.go`, `internal/core/scanner.go`

- **症状**：扫描结束那一刻界面卡顿约 260ms。
- **根因**：`MergeDiscovered` 在主线程上对 1300 多个发现路径逐个 `os.Stat`，并在内层循环反复规范化路径。
- **防护**：worker 先调 `DropVanishedDiscovered`；`MergeDiscovered` 只做内存里的白名单与重叠判断。回归见 Note。
- **禁止回退**：不能把 `os.Stat` 等文件系统调用放回主线程的合并或任何 `publish` 回调里。

---

## P78 Windows 单实例必须在提权前检测，且跨完整性级别可见

Note: `2026-10-25-single-instance.md`
Paths: `cmd/quick-cleaner/main.go`, `internal/platform/single_instance_windows.go`

- **症状**：重复打开会多开；或者每次重复打开都先弹 UAC；或者普通权限的启动看不到管理员实例，又开出一个。
- **根因**：管理员进程创建的内核对象默认带 High 完整性标签，普通进程无法打开或写入；MyGo 的单实例套接字放在临时目录，提权到另一个管理员账户时目录也不同；检测放在提权之后就会先弹 UAC。
- **防护**：会话级 `Local\` 互斥量和唤醒事件，SDDL 授予已认证用户同步与发信号权限，并把完整性标签降为 Medium；句柄不可继承；`main` 在 `RelaunchAsAdminIfNeeded` 之前调用 `InstanceRunning`，提权后再 `AcquireInstance`，抢锁失败也只唤醒。回归见 Note。
- **更新重启**：`App.Relaunch` 在旧进程退出前就启动新进程，`run.go` 在 `OnQuit` 里调 `platform.ReleaseInstance()` 先交出互斥量和唤醒事件（`TestReleasedInstanceLetsTheRelaunchTakeOver`）；不能去掉，否则更新后新进程只唤醒正在退出的旧进程，应用不再回来。
- **禁止回退**：不能在 Windows 上改用 MyGo 的套接字锁；不能去掉 SDDL 里的 `S:(ML;;NW;;;ME)`；不能把检测挪到提权之后；不能让互斥量句柄可继承；不能改成 `Global\\`。

---

## P79 路径断言不能比较 8.3 短名与长名

Note: `2026-10-25-shortcut-83-name.md`
Paths: `internal/platform/apps_shortcut_windows.go`

- **症状**：`TestAppShortcutNativeReadOnly` 在启用 8.3 短名的卷上必红，失败信息里 `ok=true` 但路径被判不等；同一份代码在 windows-latest 上却是绿的，于是本地红灯容易被当成环境噪声忽略。
- **根因**：`t.TempDir()` 返回 `MEIMIN~1` 形式的短名（本机 `D:\code\QUICK-~1\...`），而 `IShellLink::GetPath` 与 `CanonicalAppPath`（`GetFinalPathNameByHandle`）返回长名，`strings.EqualFold` 比较两者永远不等。
- **防护**：测试改用 `sameAppPath`，两侧都过 `CanonicalAppPath` 后再比，取不到 canonical 形式时退回字面比较；`8.3 short path` 子用例用 `windows.GetShortPathName` 显式构造短名场景。回归见 Note。
- **禁止回退**：不能把 `sameAppPath` 改回直接 `strings.EqualFold` 比较原路径；不能因为 CI 不红就删掉 `8.3 short path` 子用例；不能改 `CanonicalAppPath` 去返回短名形式（会把卷设置泄漏进应用清单匹配）。

---

## P80 卸载进行中必须整页替换应用视图

Note: `2026-10-25-uninstall-page-replaces-apps-view.md`
Paths: `cmd/ui-gallery`, `internal/ui/apps_page.go`

- **症状**：卸载应用时进度页像是浮在列表上，底下卡片、标签页与统计从它后面透出来，和 Rust 的卸载过程页完全不是一个东西。
- **根因**：Go 端把 `uninstallProgress` 插在应用页面列里、其余内容照常渲染；Rust 是整页替换（`View::Apps if self.residual.uninstall.is_some() => render_uninstall_progress(self)`），且卸载页自带 CARD 背景与 40px 内边距。
- **防护**：`AppsPage.RenderContent` 在 `Uninstalling` 时只渲染卸载页并早退；布局对齐 Rust（560px 居中列、64px 应用徽章、6px 进度条、36px 阶段行、keep-open 脚注）。回归见 Note。
- **禁止回退**：不能把卸载页改回与列表同页渲染（会重新出现透底和卸载中仍可点的列表按钮）；不能去掉整页 CARD 背景或 40px 内边距；不能把进度条改回 8px。

---

## P81 应用名带版本号时，残留模糊匹配仍要认出短目录名

Note: `2026-10-25-residual-versioned-display-name.md`
Paths: `internal/residuals/apps_residual_windows.go`

- **症状**：卸载后残留页显示「0 项关联残留」，但 `%APPDATA%\<产品名>` 明明还在；换成不带版本号的同类应用就能扫到。
- **根因**：`Name` 取 Windows 的 `DisplayName`，常把版本写进名字（`MiniMax Code 3.0.74` → `minimaxcode3074`，15 字符）；候选目录 `MiniMax`（7 字符）走「应用名包含候选」的反向包含规则，要求 `7*2 >= 15`，不成立即被拒。Rust 的 `norm`/`name_matches` 同源，所以两边都有这个盲区。
- **防护**：`windowsResidualShortName` 剥掉尾部纯数字版本段（含 `v` 前缀）后再匹配，精确目录也再试一次短名 token；剥完不足 3 字符或本身就是通用名（`App 2` → `App`）则保留原名。回归见 Note。
- **禁止回退**：不能为了命中短名就把反向包含的比例（`size*2 >= 名字长度`）整体放宽；不能改成按发布者目录匹配（`Google`/`Tencent` 会跨产品误报）；不能只改 Rust 或只改 Go 让两个版本分叉。

---

## P82 应用菜单只留 macOS，页面控件按 Rust 参照决定有没有

Note: `2026-10-27-sidebar-matches-rust-reference.md`
Paths: `internal/app/dialogs.go`, `internal/app/root.go`, `internal/ui/dashboard.go`

- **症状**：Windows 原生标题栏下面又出现一条写着「QuickCleaner」的菜单栏；修完菜单后侧栏底栏又多出一个「自动检查更新」复选框，把 190px 宽的设置区挤到「English」胶囊贴边框、版本号被顶到边缘。
- **根因**：`installMenu` 在所有平台都装了 macOS 风格的应用菜单（`Label: "QuickCleaner"`），MyGo 在 Windows/Linux 把它画进客户区。修这一点时**误判**了「菜单是该设置的唯一入口」——Rust 参照的 `auto_check_updates` 只有持久化与调度读取，全仓库没有任何 UI 写入点，侧栏底栏本来就只有三行（已释放空间、语言胶囊、版本）。于是补出来的控件本身就不该存在。
- **防护**：`installMenu` 只在 `darwin` 执行，`AutoHideMenuBar` 撤掉；侧栏底栏与 `src/ui/shell/sidebar.rs` 逐行对齐，删掉 `Dashboard.AutoCheck`、`DashboardActions.SetAutoCheck` 与对应文案。`AutoCheckUpdates` 的持久化、`UpdateController` 的调度判断照旧保留，自动检查仍按设置生效。回归见 Note。
- **禁止回退**：不能把应用菜单重新装回 Windows/Linux（会再出现重复标题栏）；**不能再用「某个设置会失去入口」当理由补 Rust 里不存在的页面控件**——先去参照树里确认有没有 UI 写入点；不能让同一设置同时存在于菜单和页面；`删除到回收站` 的唯一入口是磁盘透视页的 `disk-recycle` 复选框。

---

## P83 清理之后的列表要按失败清单剪枝，不能整页重扫

Note: `2026-10-25-declutter-prune-and-residual-confirm.md`
Paths: `internal/app/root.go`

- **症状**：冗余整理清理失败后，刚提示失败的那些条目又作为「新结果」整批出现在列表里，看起来像同一次清理把清理项显示了两遍。
- **根因**：收尾回调是 `Scanned = false; scanDeclutter()`，清理结束就整页重扫；重扫只认磁盘现状，分不出「刚才失败」和「本来就在」。
- **防护**：`pruneDeclutter` 只摘掉真正移走的行，判定要求三条同时成立——已勾选、报告没失败、路径确实不在了；分组页签在剩不到 2 项时整组移除。回归见 Note。
- **禁止回退**：不能在清理后改回整页重扫；不能只按 `CleanReport.Failed` 摘除而不核验路径（报告说成功但文件还在时会把仍在盘上的条目从界面抹掉）；不能把未勾选的行一起删掉。

---

## P84 残留清理不需要二次确认，但安全核验不能跟着删

Note: `2026-10-25-declutter-prune-and-residual-confirm.md`
Paths: `internal/app/root.go`

- **症状**：勾选残留项、点清理，还要再点一次确认框里的「确认永久删除」；Rust 版本没有这一步。
- **根因**：Go 端在 `requestResidualClean` 里加了 `r.ask("清理选中的残留？")`，而 Rust 的 `clean_selected_residuals` 直接执行——勾选并按下按钮就是显式同意。
- **防护**：去掉确认框，直接进入清理；归属、占用、撤离证据的核验与「未知归属整批拒绝」保持原样。回归见 Note。
- **禁止回退**：不能把确认框加回来（与参照不一致且被用户明确否掉）；不能因为去掉确认框就跳过 `residualAuthority`/`orphanAbsent` 的核验或允许部分删除；未知归属时仍必须整批拒绝并如实报告未清理。

---

## P85 清理残留后不能自动重开残留面板

Note: `2026-10-25-residual-clean-keeps-review-closed.md`
Paths: `internal/app/root.go`

- **症状**：清理残留后，面板又弹一次——全清掉时显示「0 项关联残留」，有失败项时重开的还是那批删不掉的条目，看起来像「点一次弹一次」。
- **根因**：`requestResidualClean` 的收尾无条件调用 `showResiduals(result, app)` 重开面板；Rust 在同样位置写的是 `this.residual.result = None`，注释说明「删不掉的多半会一直删不掉」。
- **防护**：收尾改为关闭面板（`ResidualsOpen=false`、`Residuals=nil`、尺寸与 `Occupancy` 清空），只把幸存条目留在 `r.residual.Items`；计数交给 `finishCleanup` 的提示与历史记录。回归见 Note。
- **禁止回退**：不能在清理后重新打开残留面板；不能只在有剩余项时才重开（同样是点一次弹一次）；不能把剩余项合并进下次扫描结果；卸载流程里「卸载后立刻看残留」的那次展示不属于本约束。

---

## P86 官方卸载器失败时不能把原始退出码当文案

Note: `2026-10-25-uninstall-failure-notice.md`
Paths: `internal/app/uninstall_notice.go`, `internal/app/apps.go`, `internal/residuals/apps_uninstall_registered.go`, `internal/residuals/apps_uninstall_appx.go`, `internal/residuals/registered_remnant_windows.go`, `internal/residuals/apps_residual_clean_windows.go`

- **症状**：卸载失败只显示一行英文 `Capability step failed: uninstaller exited abnormally: exit code: 0x8a150057`，中文界面对着一句英文和十六进制码，既不知道有没有删东西，也不知道下一步做什么。
- **根因**：`apps.go` 用 `core.SameText(err.Error())` 直接把错误原文当展示文案；真实原因（winget 便携包哈希与 ARP 登记不一致，`0x8A150057`）只在 winget 日志里。
- **防护**：卸载计划向界面保留原始错误类型，仍登记时只能对独立复核通过的残留发起手动确认。已知失败类型包括 `UninstallerExitError`/`ErrUninstallNotSettled`/`StillRegisteredError`；**可恢复的 winget 拒绝（`0x8A150057` 便携包哈希漂移）自动追加 `--force` 重试一次**，形态与既有 `0x8A15007D` 桌面用户重试一致；`uninstallFailureNotice` 产出双语提示，说明未删除任何文件、保留退出码，`Forced` 为真时如实说「已自动加 --force 重试」；未分类错误仍用原文。回归见 Note。
- **禁止回退**：不能把 `err.Error()` 直接塞进 Notice（会再次出现整句英文）；不能为了本地化丢掉退出码（报障需要它）；不能在卸载失败后改用删除文件兜底（会绕过官方卸载器的校验）；不能给未分类错误编翻译；**不能把用户指到「设置 → 应用」**——winget 包的 ARP `UninstallString` 就是同一条 `winget uninstall` 命令，照做只会同样失败；**不能把 `--force` 重试退回成提示用户自己跑**——那是程序能做的恢复动作；已带 `--force` 的命令不能重复追加。

---

## P87 厂商启动器不在登记安装目录下，不能再列成未登记应用

Note: `2026-10-25-vendor-launcher-dedup.md`
Paths: `internal/residuals/apps_discovery.go`

- **症状**：Qoder、Qoder CN 各出现两次：一条是登记的 `Qoder 0.4.11`，另一条是约 115 KB 的「未登记 · 无官方卸载入口」。
- **根因**：快捷方式指向 `%LOCALAPPDATA%\Qoder\Qoder Launcher\Qoder Launcher.exe`，不在登记安装目录 `%LOCALAPPDATA%\Programs\Qoder` 之下，子树覆盖判断漏掉了它。
- **防护**：`discoverAppCandidates` 只在两条同时成立时不列这个快捷方式候选：快捷方式名等于去掉版本号的登记名；目标的某一级祖先目录与安装目录同名。只隐藏条目，不授予删除权。回归见 Note。
- **禁止回退**：不能只凭快捷方式名或只凭目录名认领（同名便携版会消失）；不能用前缀或包含匹配（`Qoder` 会认领 `Qoder CN`）；不能借此把启动器目录当成登记应用的卸载范围（P14）。

---

## P88 面板专属的说明不能塞进共享的 Notice 字段

Note: `2026-10-25-residual-notice-leak.md`
Paths: `internal/app/root.go`, `internal/ui/apps_page.go`

- **症状**：关掉残留面板后，应用页正文顶部一直挂着一条橙色横幅「仅清理单独确认的残留；删除前重新验证应用不存在、目标身份及占用。」，下面跟着统计卡片，看起来像页面级的警告。
- **根因**：`showResiduals` 把面板说明写进 `r.apps.Notice`，而 `Notice` 同时在面板内和页面正文两处渲染；关闭面板只置 `ResidualsOpen = false`，全仓库唯一的清空点在应用列表重扫完成时，于是说明留在正文。文案本身也混用了 `目标身份`/`占用` 这类内部术语。
- **防护**：拆出 `AppsPage.ResidualNotice` 只供面板渲染，`Notice` 继续承担真实错误提示；新增 `closeResiduals()` 统一关闭面板并清说明，`CloseResiduals` 动作与清理收尾都走它。回归见 Note。
- **禁止回退**：不能把面板说明写回 `Notice`（会重新泄漏到正文）；不能在关闭时直接清空 `Notice`（会连真正的失败提示一起抹掉）；不能让面板状态有多个关闭入口，绕过 `closeResiduals`；文案不能再出现「目标身份」「占用」这类用户读不懂的词。

---

## P89 Caskroom 里的旧式 cask 不能拦住所有应用的卸载

Note: `2026-10-27-cask-legacy-receipt.md`
Paths: `internal/residuals/apps_cask_uninstall.go`

- **症状**：卸载一个跟 Homebrew 毫无关系的应用，页面报「官方卸载未正常完成：Homebrew evidence missing: /opt/homebrew/Caskroom/<旧记录>/.metadata/INSTALL_RECEIPT.json」。
- **根因**：归属盘点要遍历整个 `Caskroom` 找「谁拥有所选应用」，任何一条记录的收据缺失都被当成错误上抛，于是任意一条异常记录都会拦住全部卸载。现场的旧式 cask由 Homebrew 早期版本安装，只有清单、没有 `INSTALL_RECEIPT.json`。
- **防护**：收据缺失按空收据继续盘点——记录仍然入表、仍然凭清单里的 `app` artifact 认领归属，但拿不到 `source` 证据时 `Supported` 恒为 false，永不授权卸载；收据存在却读不出（损坏、非法 UTF-8、被指向外部）仍然整条报错。处理器路径的封闭性判断两侧都用真实路径：先按原样做一次（拒绝 prefix 以下任何一跳链接），解成真实路径后再用规范化过的 prefix 复核一次，挡住 `/var → /private/var` 这类别名导致的「真实目标 vs 别名根」误判。回归见 Note。
- **禁止回退**：不能跳过没有收据的 cask 目录（会让真正属于它的应用失去归属拦截）；不能把整个盘点错误降级成 warning 继续跑（等于放过被改坏的记录）；不能因为「旧记录无授权」就把 `Supported` 或 `Scope.Apps` 的判据放宽；不能直接删 Caskroom（P65）；不能用应用名或 Bundle ID 猜 token（P65）；不能只把处理器路径规范化而把根留在别名形态上。

---

## P90 挂载卷（DMG）里的副本不是安装，常驻说明不是警告

Note: `2026-10-27-dmg-volume-and-residual-banner.md`
Paths: `internal/platform/apps_inventory_macos.go`, `internal/platform/apps_bundle.go`, `internal/ui/apps_page.go`

- **症状**：卸载应用后点「彻底清除所选」，面板原样不动，只剩一行「残留清理授权无法验证」；三个置信度「确定」的项目上方同时压着两条橙色横幅。
- **根因**：①`BundleIsStillInstalled` 把 LaunchServices 登记也当成「仍安装」的肯定证据，而从 DMG 拖进应用程序后安装盘常常一直挂着，`/Volumes/Example/Example.app` 被登记成安装，于是刚删掉主程序的应用永远清不掉残留（Rust 参照只用 `mdfind` + 索引哨兵，不吃挂载卷副本）。②`ResidualNotice` 是每个面板都有的固定说明，却用橙色警示样式画在标题下方，看起来像待处理事项。
- **防护**：判据收敛成「这个路径能不能装应用」——`macInstalledLocation` 排除 `~/Library/Caches` 下的 bundle 副本，镜像探针只排除 hdiutil 确认的磁盘镜像挂载，外置 SSD、其他 APFS 卷和网络卷上的真实应用仍算安装；Spotlight、标准根、LaunchServices 与归属补查必须共用同一过滤。镜像信息测不出时保留安装保护（fail closed）。常驻说明降为列表下方的灰字脚注，橙色只留给真实警示（`Notice`、占用、系统扩展）。回归见 Note。
- **禁止回退**：不能用 `/Volumes/` 前缀或设备号不同代替镜像证明（会误伤正常外置卷安装）；不能只在一处入口做排除（`mdfind`、`macRegisteredLive`、`macWorkspacePaths` 各走各的，漏一处就复发——缓存备份曾从登记分支漏回来）；不能在卷身份 `known=false` 时当作「不在本机」（那是放行删除的方向）；不能为此删掉 LaunchServices 登记这道证据；不能把常驻说明搬回标题下方的警示位。

---

## P91 残留清理开始时必须立即收起弹窗，且单项复核不能跑全量 lsregister

Note: `2026-10-27-residual-clean-speed-and-dialog-obscure.md`
Paths: `internal/app/residuals.go`, `internal/app/root.go`, `internal/platform/apps_inventory_darwin.go`, `internal/platform/apps_inventory_macos.go`

- **症状**：点击残留清理后，残留弹窗迟迟不关且按钮置灰，进度条被遮挡在弹窗背后底层显示 `0 个文件 / 0 B`；清理几 MB 的残留前置等待卡顿长达近 10 秒。
- **根因**：①`requestResidualClean` 仅在清理完成的回调中才关闭弹窗，执行期间弹窗遮挡主窗口底栏进度条；且 `core.NewCleanProgress` 传入 `(0, 0)` 导致总量缺失。②`BundleIsStillInstalled` 对单一 ID 的卸载复核错误调用了全系统的 `macRegistrationIDs`（`lsregister -dump` 40 万行），导致删除前卡顿 6~9 秒。
- **防护**：清理启动时立即调用 `closeResiduals()` 收起弹窗，备份现场以便未通过授权时完整恢复；正确统计选中项传入 `NewCleanProgress(len, bytes)`；单项 Bundle ID 卸载复核直接采用原生针对性 API `macWorkspacePaths` 结合卷过滤，剥离全系统 40 万行的全量转储调用。回归见 Note。
- **禁止回退**：不能等到后台清理结束才关弹窗（会导致进度条在后台被遮挡）；不能在失败时丢弃面板状态与说明（用户需要看失败原因）；不能向进度条传入 0 统计；不能恢复 `BundleIsStillInstalled` 中的全量 `macRegistrationIDs` 调用。

---

## P92 智能清理导航必须自动触发首扫并提供未扫兜底，页面占位必须保留粒子动画

Note: `2026-10-27-junk-empty-scan-and-apps-spinner.md`
Paths: `internal/app/root.go`, `internal/ui/junk.go`, `internal/ui/indicators.go`, `internal/ui/apps_page.go`

- **症状**：初次进入「智能清理」页面时中间无内容呈空白，底栏留着 0B 的清理胶囊；「软件卸载」检索中占位呈静态灰字，无任何转动动效。
- **根因**：①`Navigate(view.Junk)` 遗漏了未扫描自动触发 `scanJunk()`，且 `JunkPage` 缺乏 `!Scanned && !Scanning` 的空状态分支，直接落入 `else` 渲染空容器。②`apps_page.go` 移植时占位仅写了两行纯文本，遗漏了 Rust 的 `LoadingState`（64px 8 瓣轨道旋转圆点 + 呼吸光晕 + 动态省略号）。
- **防护**：`Navigate(view.Junk)` 未扫描时自动启动扫描；`JunkPage` 增加 `unscannedPrompt` 引导视图与「开始全面扫描」按钮，未扫描时收起底部清理胶囊；在 `indicators.go` 中实现 64px `orbitSpinner` 与 `loadingState`，为「软件卸载」与「智能清理」提供与 Rust 一致的平滑帧绘制粒子动画。回归见 Note。
- **禁止回退**：不能在 `Navigate(view.Junk)` 时漏掉自动扫描；不能让未扫描的 `JunkPage` 渲染空白；不能在页面扫描占位中使用静态纯文本替代粒子动效。

---

## P93 Unix 索引里的反斜杠是文件名字符，不能套 Windows 分隔符规则

Note: `2026-10-28-index-native-filenames.md`
Paths: `internal/diskindex/disk_index_cache_format.go`, `internal/diskindex/disk_index_cache_overrides.go`

- **症状**：智能清理反复报 `invalid disk index: unsafe name component`，数百万节点索引无法复用，缓存扫描和构建产物发现退回逐目录遍历。
- **根因**：合法 macOS 文件名里含反斜杠；全树校验和增量快路径都无条件拒绝 `/` 与 `\`，把 Windows 路径分隔符规则套到了 Unix。
- **防护**：base/delta 与增量快路径共用 `validDiskIndexName`，遵守本机分隔符；回归覆盖合法名称保存、旧索引加载、路径查找、增量更新与危险名称拒绝。决策及红绿证据见 Note。
- **禁止回退**：不能在 Unix 上无条件拒绝反斜杠；不能在 Windows 上一并放开；不能只修一条校验路径；不能借修复允许空名、`.`、`..`、斜杠或 NUL；真实损坏须重建，不能跳过坏节点后宣称覆盖完整。

---

## P94 根挂载点 `/` 不能归一化成空字符串后被共享索引丢弃

Note: `2026-10-28-junk-root-index.md`
Paths: `internal/core/junk_index.go`

- **症状**：整盘索引成功加载，智能清理仍隐式走 live 遍历，缓存目标继续花数秒逐文件统计。
- **根因**：`Norm` 去掉尾部分隔符，`normMount("/")` 成了空串；规划器丢根树，query 与卷归属也匹配不到根卷。
- **防护**：根卷保留 `/`，规划、卷归属与 query 共用根卷包含绝对路径的语义，更具体挂载点继续优先。回归用磁盘上不存在的索引哨兵数据证明真的走索引，见 Note。
- **禁止回退**：不能只检查 `owner.Load` 成功就宣称扫描复用索引；不能只修规划器而漏 query；不能为了保住根卷改全局 `Norm`；不能把根索引存在当成跳过未知覆盖与实时目标身份检查的理由。

---

## P95 笔记锚点检查只认 Rust/Python，新增语言会全量误报

Note: `2026-10-28-go-anchor-check.md`
Paths: `scripts/check-anchors-vs-tests.py`

- **症状**：Go 迁移后 `Bound anchors are real tests` 作业恒红，报告 94 个锚点「不是任何已列出二进制里的测试」，而这些测试在引用文件里真实存在。
- **根因**：`scripts/check-anchors-vs-tests.py` 只对 `.py` 锚点做文件内 `def` 校验，其余一律和 `cargo test --list` 清单比对；CI 也只产 Rust 清单。Python 锚点曾因同一缺口全红过一次，Go 锚点又重演。
- **防护**：`.go` 锚点按 `^func <name>(` 在引用文件内校验，与 `.py` 的 `def` 同级；Rust 继续走清单并集。回归见 Note。
- **禁止回退**：不能把新语言锚点直接塞进 Rust 清单比对；不能因为「Go 测试在 go.yml 里会跑」就删掉 verify-anchors 的绑定检查；新增语言必须先登记声明形式并补一条 red/green。

---

## P96 页面根列用 Fill() 会越过顶栏压到底部状态栏

Note: `2026-10-28-junk-clean-bar-overlap.md`
Paths: `internal/ui/junk.go`

- **症状**：窗口高度较矮（约 810 DIP 以下）时，智能清理底部的「已选择清理」胶囊条压到全局状态栏上，按钮底边被窗口裁掉；窗口拉高后自行消失，容易误判为截图裁剪。
- **根因**：`JunkPage.RenderContent` 的根列用 `Fill()`（高度 100%），它位于 44px 顶栏之后，却按整列高度取尺寸，比剩余空间多出顶栏高度；内容区没有裁剪，多出的部分直接覆盖到底部状态栏。
- **防护**：页面根列改用 `Grow(1).FillWidth().MinHeight(0)`，与其他页面一致，只占顶栏之后的空间；`TestJunkCleanBarStaysAboveTheStatusBar` 在 900/800/700/600 高度下锁住胶囊条底边不越过状态栏。回归见 Note。
- **禁止回退**：不能把根列改回 `Fill()`；不能只在窗口高度上做特殊判断（换顶栏高度或 DPI 后又会复发）；不能删除短窗口高度的断言。

---

## P97 加载指示器不响应减少动画设置，必须始终动

Note: `2026-10-29-indicators-ignore-reduce-motion.md`
Paths: `internal/ui/indicators.go`

- **症状**：Windows 下扫描没有任何动画，界面像卡死。「调整为最佳性能」、RDP、辅助功能「动画效果」关掉时必现；Rust 版不读该设置、一直动，所以被当成版本回退。先修成 500ms 低频步进，用户在 RDP 下实测仍然觉得不流畅。
- **根因**：`ReduceMotion` 时各指示器画一张静态图并**不再调用** `Painter.AnimationFrame()`，静默扫描阶段连一帧重绘请求都没有。「减少动画」被实现成了「零重绘」。
- **防护**：`internal/ui/indicators.go` 的 `indicatorNow` 统一发帧策略——不读 `Preferences().ReduceMotion`，一律 `Painter.AnimationFrame()` + 当前绘制时钟，与 Rust 参照一致；`TestIndicatorsAnimateUnderReducedMotion` 断言四个指示器在该设置下仍持续请求帧且画面变化。回归见 Note。
- **禁止回退**：不能给加载指示器加回 ReduceMotion / `still` 分支（静止或步进都算回退）；新增加载指示器必须走 `indicatorNow`；MyGo 自带控件的偏好行为不动，那是框架层的事。

---

## P98 磁盘透镜删除后在内存索引里摘除，不能全量重扫

Note: `2026-10-29-disk-delete-prunes-index.md`
Paths: `internal/app/disk.go`, `internal/diskindex/disk_tree.go`

- **症状**：磁盘透镜删任意文件后整卷重新加载数秒，浏览位置弹回根目录。
- **根因**：删除收尾写成 `disk.Loaded=false + scanDisk()`，重解析 $MFT 并重置 `currentNode`；Rust 参照是内存摘除。
- **防护**：`pruneDiskPaths` 对已从盘上消失的目标 `RemoveSubtreeInplace`，祖先尺寸与 `searchTrees`（同一棵树）自动一致，`currentNode` 退到最深存活祖先；`TestDiskDeletePrunesTreeAndKeepsPosition` 锁定。回归见 Note。
- **禁止回退**：不能把删除收尾改回整卷重扫；不能摘除仍在盘上的目标（删除失败/被保护跳过的节点必须留下）；改树前必须先取消在飞的文件搜索 goroutine。

---

## P99 拖拽授权面板的箭头动画不能漏迁，也不能每次显示都重启

Note: `2026-10-29-fda-arrow-bounce.md`
Paths: `internal/platform/permission_drop_darwin.go`

- **症状**：Go 版完全磁盘访问拖拽提示的箭头静止，没有 Rust 版的弹跳引导。
- **根因**：只迁移了箭头视图和引用，没有迁移 Core Animation；若在每次轮询显示时无条件添加动画，也会不断重置进度而近乎静止。
- **防护**：箭头启用 layer，创建与显示时检查 `bounce`；存在则保留，丢失才补挂。参数、幂等与补挂回归见 Note。
- **禁止回退**：不能用静态箭头替代；不能每次显示覆盖已有动画；不能只在创建时挂载而遗漏再次显示时的恢复。

---

## P100 敏感文件权限不能只依赖创建模式

Note: `2026-10-29-private-persistence-permissions.md`
Paths: `internal/core/log.go`

- **症状**：历史、设置和轮转日志为 0644，索引临时文件也可能暴露路径。
- **根因**：创建模式受 umask 影响，写已有文件不会修改权限，rename 轮转保留旧权限。
- **防护**：写入前收紧已有文件权限，日志启动时处理旧文件；索引临时文件创建与写入前限制为 0600。回归见 Note。
- **禁止回退**：不能仅改新建文件模式或仅保护当前日志；不能在收紧失败后继续写敏感内容。

---

## P101 发现扫描不能逐项复制规则或为标志查询分配完整名字

Note: `2026-10-29-discovery-scan-allocations.md`
Paths: `internal/core/devscan.go`, `internal/core/rule_directories.go`, `internal/diskindex/disk_tree.go`

- **症状**：整盘索引已在内存，重复扫描仍慢；8352 个命中的发现扫描累计分配约 4.61 GiB。
- **根因**：每个命中 JSON 深拷贝整份规则包；映射节点的标志与标签查询又反复复制和解码名字。
- **防护**：每轮共用一份冻结规则，各目标身份与计划仍独立；已校验映射直接读取标志与比较标签名，覆盖和新增节点优先。红绿与语义回归见 Note。
- **禁止回退**：不能把 `NewRuleRef` 放回逐项命中循环；不能改为共享调用方的可变规则；不能用跳过索引完整校验、标签签名或实时路径证据来换速度。

---

## P102 增量子树权限失败不能升级成整盘重建

Note: `2026-10-29-index-local-permission-coverage.md`
Paths: `internal/diskindex/disk_index_macos.go`, `tools/indexbench`

- **症状**：缓存读入只需约 2 秒，重复扫描却每轮等待近 100 秒。
- **根因**：一个子目录的 EPERM/EACCES 使整次增量失败，交互 owner 随即全盘重建。
- **防护**：权限失败保留旧子树并标记未知覆盖，其他子树继续更新；成功重扫才恢复覆盖。回归见 Note。
- **禁止回退**：不能将不可读子树视为空或完整覆盖；不能为避免重建而吞掉其他结构错误或取消。

---

## P103 索引压实后不能继续在旧映射上累积 delta

Note: `2026-10-29-index-compaction-rebind.md`
Paths: `internal/diskindex/disk_index_macos.go`, `internal/diskindex/disk_index_persistence.go`

- **症状**：每次水位更新都耗费十几秒重新压实，而非写入很小的增量。
- **根因**：压实发布了重新编号的新 base，owner 仍持有旧 base 的映射和 slot。
- **防护**：单写者后台保存完成后完整重载已发布缓存，仅为仍匹配快照与事件水位的 owner 采用新映射，下一轮相对新 base 写入 delta。回归见 Note。
- **禁止回退**：不能只改 checksum 或放宽 base 绑定检查；不能把旧节点编号直接写入新 base。

---

## P104 映射树的少量增量不能重建全卷子节点表

Note: `2026-10-29-mapped-snapshot-edges.md`
Paths: `internal/diskindex/disk_tree.go`

- **症状**：数百万节点的安静刷新仍分配数 GiB，克隆和数组重建各耗时约一秒。
- **根因**：Clone 与刷新结尾各遍历整卷、解码名字并重建所有边，计数也解码无关名字。
- **防护**：共享不可变 base 边、复制修改列表与 slot 覆盖；子节点读者统一使用快照视图，计数只读标志；祖先 scratch 为追加节点预留增长容量，不能逐项重分配全卷数组。回归见 Note。
- **禁止回退**：不能共享可写覆盖列表，不能遗漏 delta 校验或发现通道的边读取。

---

## P105 部分覆盖不能触发已覆盖代码目录重复遍历

Note: `2026-10-29-partial-index-discovery.md`
Paths: `internal/core/devscan.go`, `internal/core/junk_index.go`, `tools/indexbench`

- **症状**：单树发现约 1.2 秒，GUI 完整发现却约 17 秒。
- **根因**：home 下任意 blocked 子树让完整发现规划在索引后再扫描所有 CodeRoots。
- **防护**：实时回退跳过已做索引发现且完整覆盖的分支，未知与缺项继续实时探测；每轮预处理未知路径，避免逐目录重做所有 gap 的归一和路径比较；CLI 用 product-discovery 覆盖完整规划。回归见 Note。
- **禁止回退**：不能为加速关闭未知目录回退，不能把单函数基准时间报告为 GUI 总耗时。

---

## P106 macOS 采集的未来时间戳不能阻止整个检查点保存

Note: `2026-10-30-index-native-time-bounds.md`
Paths: `internal/diskindex/disk_index_cache_format.go`, `internal/diskindex/disk_index_macos.go`

- **症状**：原生文件 mtime 大于 uint32 后，后台保存报 entry exceeds v7 representation，重启重复回放旧水位。
- **根因**：内存扫描与增量采集保留 64 位时间，但 v7 只存 32 位；spill 已饱和，内存通道遗漏。
- **防护**：macOS 采集时间采用与 spill 一致的饱和政策，正常值不变；范围错误报告节点和字段，通用写入继续严格验证。回归见 Note。
- **禁止回退**：不能直接强转回绕到旧时间，不能删格式检查或跳过目标来推进水位；没有现场节点证据不能把所有范围错误都归因为时间。

---

## P107 增量覆盖清理不能逐文件扫描所有未知缺口

Note: `2026-10-30-index-batch-coverage-clearing.md`
Paths: `internal/diskindex/disk_index_macos.go`

- **症状**：子树扫描只有百毫秒，应用 2 万条事件却超过十秒。
- **根因**：每个文件比较全部重扫根，每次删除又逐项清理全部 blocked 路径，反复 filepath.Rel。
- **防护**：查询规范化路径集合，批量收集清除范围，仅一次过滤旧缺口；新子树的未知覆盖独立追加。回归见 Note。
- **禁止回退**：不能用裸前缀匹配路径，不能将本轮新缺口或权限失败根一起清掉。

---

## P108 映射加载不能先复制整树再丢弃副本

Note: `2026-10-30-mapped-index-load.md`
Paths: `internal/diskindex/disk_index_cache_format.go`, `internal/diskindex/disk_tree.go`

- **症状**：已有 mmap 的冷加载仍分配 GiB 级 heap，压实重载重复同样成本。
- **根因**：先完整构造 records、slots、名称和子节点矩阵；小 delta 又重复验证整个基底。
- **防护**：共用头部与 checksum 验证，直接检查映射记录/CSR，以已校验基底加全量变更验证 delta；子节点视图按小端读取，乱序合法行保留旧 slot 查询顺序。回归见 Note。
- **禁止回退**：不能跳过名称、父关系、CSR、覆盖、统计或水位检查；不能按机器端序 unsafe 解释数据，不能让新快照修改映射。

---

## P109 已有序索引压实不能重建矩阵再排序

Note: `2026-10-30-ordered-index-encoding.md`
Paths: `internal/diskindex/disk_index_cache_format.go`

- **症状**：后台压实仍为数百万节点建立邻接矩阵和 DFS 顺序，再排序回原顺序。
- **根因**：通用拓扑重排被用于已满足 parent-first 的映射快照，重复分配和解码名字。
- **防护**：检测有序后直接 remap、按引用重新 intern 名称，在输出 CSR 中累计计数并复用游标；forward-parent 输入仍拓扑重排。回归见 Note。
- **禁止回退**：不能对 forward-parent 树套用有序写入，不能保留全部旧名字池而不回收死节点名字，不能改持久化 ABI 来掩盖不一致。

---

## P110 首次 spill 构建不能重复编码发布或接受截断尾名称

Note: `2026-10-30-spill-index-publication.md`
Paths: `internal/diskindex/disk_index_cache_format.go`, `internal/diskindex/disk_index_macos.go`, `internal/diskindex/disk_index_mapped_unix.go`

- **症状**：首次构建落盘重复多次，逐文件祖先聚合、逐记录 syscall 和 heap 物化放大耗时；截断尾名称还能替换旧检查点。
- **根因**：spill 构建后重编码，owner 又执行 Save；读到完整 header 后将缺失名称的 EOF 当正常结束。
- **防护**：缓冲两遍读取、倒序聚合；完整验证后按旧水位和 coverage-first 协议发布构建文件，重新加载正式只读映射；名称缺失返回 UnexpectedEOF。回归见 Note。
- **禁止回退**：不能返回 writer-owned 映射、跳过验证或水位检查；不能为已发布 spill 再保存同一全量树；不能给借用映射 wrapper 自动 unmap。

---

## P111 原生枚举不能逐目录分配大缓冲或超时提前复用

Note: `2026-10-30-native-walk-buffer-reuse.md`
Paths: `internal/platform/disk_walk_darwin.go`

- **症状**：百万目录原生扫描累计分配约 249 GiB，GC 与 CPU 开销高。
- **根因**：每次目录枚举 make 256 KiB；超时采集的底层调用还可能继续运行。
- **防护**：数组指针池，原生 worker 独占到函数真正结束；返回名称必须与 slab 独立。回归见 Note。
- **禁止回退**：不能在外层超时/取消时归还仍在使用的缓冲区，不能让返回文件名引用池内存；不能省略 no-follow、dataless 或线程内 errno 保护。

---

## P112 映射自动回收不能早于裸 CSR 视图的最后一次读取

Note: `2026-10-30-mapped-index-lifetime.md`
Paths: `internal/diskindex/disk_index_cache.go`, `internal/diskindex/disk_index_cache_format.go`, `internal/diskindex/disk_index_mapped_unix.go`, `internal/diskindex/disk_tree.go`

- **症状**：反复加载遗留旧 mmap；直接加 cleanup 又可能让保留子节点视图的读者访问已解除的映射。
- **根因**：裸 bytes 不保活持有 mmap 的 owner，GC 可以在最后一次 receiver 使用后运行。
- **防护**：正式映射登记资源 cleanup，子节点视图持有 owner；数值/名称/头部读取及解析全过程 KeepAlive；外传 header 复制，借用 spill 映射仍由 builder 管理。回归见 Note。
- **禁止回退**：不能只加 cleanup、切换索引立即 close 旧映射、使 cleanup 参数反向持有 owner，或给借用 spill wrapper 登记回收。

---

## P113 FSEvents 正向编号差大不能直接证明需要全盘重建

Note: `2026-10-30-event-id-gap-replay.md`
Paths: `internal/diskindex/disk_index_macos.go`, `internal/platform/fsevents.go`, `internal/platform/fsevents_darwin.go`

- **症状**：已经有缓存，稍后重扫首轮仍等待约一分钟；日志仅因 event-id gap 大于 400 万就 full-scan。
- **根因**：把全局编号差当作当前根目录的事件数量和历史丢失证据，绕过原生有界回放。
- **防护**：正向差值交给 Changes；保留 5 秒预算、真实丢失/回绕/根变化检查，只前进到实际交付水位。current 读取失败或回退仍请求重建。回归见 Note。
- **禁止回退**：不能恢复固定正向编号差触发重建、跳过事件推进到 current、忽略 RequiresFullScan/根重扫；后台仍不能重建整盘。

---

## P114 固定目标共享规则不能混淆 origin、scope 或目标计划

Note: `2026-10-30-fixed-target-planning.md`
Paths: `internal/core/categories.go`, `internal/core/plan_rule.go`, `internal/rules/rule_bundle.go`, `internal/core/scan_providers.go`

- **症状**：722 个固定目标规划约 0.89 秒、分配 280 MiB；规则复制消除后仍因逐目标对 Norm 分配约 119 MiB。
- **根因**：每个 provider 引用深拷贝规则，规范化循环反复计算相同路径。
- **防护**：一轮共享冻结 bundle，返回普通 snapshot 与原始 origin，各 rule/scope 独立观察与计划；去重时保存规范路径供覆盖比较复用。回归见 Note。
- **禁止回退**：不能共享可变源 Bundle、共享不同 scope 的 RuleRef、改变同源 origin/DeepEqual 去重；不能移除 preserve/冲突检查，实际目标路径不能被缓存键替换。

---

## P115 原生枚举首批结果可以转交，底层 slab 和 fd 不能提前转交

Note: `2026-10-30-native-enumeration-batches.md`
Paths: `internal/platform/disk_walk.go`, `internal/platform/disk_walk_darwin.go`, `internal/platform/disk_walk_parser.go`

- **症状**：原生批次逐条扩容后又复制首批，100 文件目录约分配 33 KiB；每个目录无条件包装 os.File。
- **根因**：忽略已验证的批次数量与独占结果所有权，把 fd 路径也走包装器。
- **防护**：第一条有效记录后一次预留，首批直接转交已拥有名称的结果；fallback 才包装，defer 只关闭 wrapper 或 raw fd 其中一个。回归见 Note。
- **禁止回退**：不能让名称引用复用 slab；不能超时提前关闭尚在 syscall 的 fd；不能双重 close 或跳过 no-follow、dataless、部分覆盖与线程内 errno 检查。

---

## P116 一个不可编码节点不能长期卡住索引检查点

Note: `2026-10-30-persist-quarantine.md`
Paths: `internal/diskindex/disk_index_persistence.go`

- **症状**：后台保存连续报 entry exceeds v7 representation，事件水位停在旧值，之后每次启动回放更长历史，最终根目录重扫退化为约 72 秒整盘重建。
- **根因**：写入校验严格拒绝整棵树，失败后没有任何修复或重试，水位无法前进。
- **防护**：保存因校验失败时在私有克隆上隔离坏节点（时间与计数饱和，名称不可编码的新增节点剪掉并把父目录标为未覆盖）后重试一次；已发布快照不改。回归见 Note。
- **禁止回退**：不能放宽 v7 写入校验或静默截断名称；不能直接修改已发布给读者的树；剪掉的节点不能不标覆盖缺口，否则发现阶段会把缺失当成不存在。

---

## P117 目录占用探测超预算只能记未知，Restart Manager 只做只读归属



Note: `2026-11-01-junk-inuse-occupancy-and-retry.md`、`2026-11-01-junk-streamlined-clean-ux.md`
Paths: `internal/platform/inuse_windows.go`, `internal/platform/occupancy_windows.go`, `internal/platform/occupancy.go`, `internal/app/junk.go`



- **症状**：几万文件的 `go-build`、包管理器缓存被列成「占用状态未知」，体感像清理失败；反之若把超预算当空闲，会删掉仍被占用的整树依赖。清理后若逐行打印数十条活跃锁跳过账单并在收尾跑数秒归属查询，会造成严重交互负担。

- **根因**：Windows 目录占用探测需要对文件逐个排他打开，旧预算 4096 项 / 3 秒太小；但预算不足时「没检查到锁」不等于没有锁。Restart Manager 能报进程名/服务身份，但单独全量探测 4.2k 文件约 10.7 秒，比排他打开慢一个数量级。

- **防护**：`scanDirLocks` 批量 1024、8 路并行排他打开，预算 16384 项 / 5 秒；不可读、链接、特殊文件与超过预算仍返回已知=false；同一批里找到锁时以锁为准。共享冲突必须在排除本进程所有并发探测句柄后复核，否则硬链接会相互制造假锁。`platform.OccupancyOwners` 与 `platform.FindLockedCacheOwners` 只复用 Restart Manager 做**只读归属/提示**，系统/其他用户/关键进程与本程序进程树绝不授予结束权限。清理完成后不再展示逐行跳过账单，改用顶部正向成果条 `JunkCleanBanner` 汇总，仅真实错误进入默认折叠的 `FailedDetails`。

- **禁止回退**：不能把探测异常当成超预算或空闲。DevBuild 整树预检可取消，无条数上限，只跳过已确认的子链接和 Junction，不得进入链接目标或跳过未知特殊文件。回收站整树操作仅在确证空闲或纯预算耗尽时允许尝试；不能把归属探测接到删除授权；不能给非缓存目标新增绕过分类的结束进程入口（P66）；不能把 Restart Manager 探测放到 UI 主线程；不能恢复清理后数十行的跳过账单面板。

- **测试**：`TestTreeBudgetDoesNotMaskErrorsOrLocks`、`TestDevBuildJunctionUnlinksOnlyProjectEntry`、`TestWindowsDirectoryProbeCoversLargeUnlockedTrees`、`TestWindowsProbeDoesNotMistakeHardlinksForExternalLocks`、`TestOccupancyOwnersReportsTheLockingProcess`、`TestJunkDetailsSeparateSkippedInUseFromRealFailures`、`TestJunkPageExclusionsFailuresAndLocalization`、`TestCacheReleaseFailureTreatsSystemOwnersAsSkipped`。

---

## P118 目标的多数失败原因不能代替叶子分类计数



Note: `2026-11-01-junk-inuse-occupancy-and-retry.md`
Paths: `internal/core/cleaner_targets.go`, `internal/cleaner/progress.go`, `internal/app/junk.go`, `internal/cli/junk_execute.go`



- **症状**：同一个目标有两个占用文件与一个权限失败，清理结果却记作失败 0、跳过 3，并显示清理完成。

- **根因**：`TargetFailInfo.Reason` 只表示一个代表原因，`FailedLeaves` 包含所有失败；按代表原因扣掉全部失败会把少数真实错误一起抹掉。

- **防护**：core 单独统计 `SkippedLeaves`；GUI 与 CLI 历史用 `CleanProgress.SplitFailures` 对原始失败记录分类，不能求和父子目标可能重复覆盖的摘要；混合目标的 `Reason` 优先选真实错误，仍显示失败详情与部分完成。

- **禁止回退**：不能按多数原因推断所有叶子都是跳过；不能只修历史数字却让混合目标隐藏真实错误；不能通过改变失败顺序让测试碰巧通过。

- **测试**：`TestTargetFailInfoPreservesMixedFailures`、`TestJunkMixedLeafFailuresKeepErrorAndExactHistory`，红绿证据见 Note。

---

## P119 占用只是提示，不能改变推荐、勾选或可清理量



Note: `2026-11-01-junk-inuse-occupancy-and-retry.md`
Paths: `internal/core/inuse.go`, `internal/platform/inuse_windows.go`, `rules/windows.toml`



- **症状**：曾在扫描阶段对每个目标逐文件排他探测，并把占用/未知项撤销推荐、禁用勾选、移出可清理量。结果：全选不再是全部；扫描结果要等探测完才出现；超过探测预算的 `node_modules`、`go-build` 等大目录几乎全被标成「无法确认安全」而无法勾选；用户进程占用也无从提示关闭应用。

- **根因**：扫描时的占用只是一个时间点的快照，清理时会变；而当时执行期按目标整体判断，一个文件被锁就放弃整个目录，扫描阶段只是把这个缺陷提前展示。真正的损失来自执行期粒度，而不是选择。

- **防护**：`ApplyBusy` 只挂 badge，不改 `Recommended`；`CleanupAvailable` 只看规则阻止；`CleanableSize`、全选、类别勾选、CLI `--all`/`--path` 都不看占用。Windows 扫描期 `DetectInUse` 不逐文件探测，badge 异步到达，不阻塞发布。占用在执行期按叶子处理（P120）。Explorer 只选择 thumbcache_*.db / iconcache_*.db 文件。

- **禁止回退**：不能因占用撤销推荐、禁用行、剔除全选或缩小可清理量；不能在扫描阶段逐文件排他探测或等占用结果再发布；不能把 Unknown 当 Clear 交给执行（执行期仍各自 fail-closed）。

- **测试**：`TestApplyBusyKeepsRecommendationAndSelection`、`TestJunkBusyItemsStayRecommendedAndSelectable`、`TestJunkLateOccupancyKeepsBadgeOnlyAndRealErrors`、`TestJunkSelectionRequiresFreshExactEligibleTarget`、`TestWindowsScanDoesNotProbeTargetFiles`、`TestWindowsThumbnailRulesSelectOnlyCacheDatabaseFiles`，红绿证据见 Note。

---

## P120 Windows 缓存清理按文件独占删除，不能退回按目标整体放弃



Note: `2026-11-01-junk-inuse-occupancy-and-retry.md`
Paths: `internal/platform/recycle_windows.go`, `internal/platform/remove_windows.go`, `internal/core/cleaner_targets.go`, `internal/cleaner/progress.go`, `internal/cleaner/cleaner_files.go`



- **症状**：选中约 8.8 GB 只释放约 486 MiB。缓存目录里只要一个文件被浏览器或系统打开，整个目录都被跳过；超过探测预算的目录同样整体跳过。

- **根因**：`CleanTargets` 先对目标做整体占用探测，Busy/Unknown 就整目标失败。另一方面，先探测再 `os.Remove` 有时间窗口，`DeleteFile` 还会删掉别人以 `FILE_SHARE_DELETE` 打开的文件。`DeleteTree` 把「子项未删」的父目录记成 `FailOther`，按文件跳过后会把普通占用变成红色失败。

- **防护**：`platform.RemoveFileExclusive` 以共享模式 0、DELETE 权限打开再设置删除标记：打开本身就是占用检查，没有探测与删除之间的窗口，也拒绝共享删除句柄。共享 Temp 不按单文件锁排除整项。普通缓存和显式永久删除逐叶执行，DevBuild 在逐叶执行前必须完成整树预检。Windows 回收站使用 IFileOperation，预删除回调拒绝永久删除，完成回调必须收到回收站对象。父目录用 `failParent` 按子项分类：全是占用/未确认则记为跳过，任一真实错误则记为失败，且不重复计数。macOS 没有共享模式，仍按目标整体判断。

- **禁止回退**：不能把 `RemoveFileExclusive` 的共享模式放宽或改回 `os.Remove`；不能用已关闭 owner 代替项目预检，不能将回收失败降级为永久删除或仅凭源路径消失确认回收成功；不能恢复「有子项失败就记 FailOther」；不能对父目录再次累加 Failed/Ignored。

- **测试**：`TestRecycleRefusesPermanentFallback`、`TestDevBuildLockPreservesEntireDependencyTree`、`TestSharedTempLockDoesNotExcludeRoot`、`TestRemoveFileExclusiveRefusesHeldFilesEvenWithShareDelete`、`TestContentsCleanupSkipsOnlyLockedLeaves`、`TestFailParentPrefersRealErrorsOverSkips`、`TestTreePermanentCleanupSkipsOnlyLockedLeaves`、`TestTreePermanentCleanupDeletesPastProbeBudget`、`TestTreeRecycleUnknownAttemptGate`、`TestJunkLockAfterScanIsSkippedWithoutFailure`，红绿证据见 Note。

---

## P121 智能清理无占用零弹窗开清，有运行应用占用时按应用集中询问一次



Note: `2026-11-01-junk-close-owner-apps.md`、`2026-11-01-junk-streamlined-clean-ux.md`
Paths: `internal/core/app_owner.go`, `internal/platform/occupancy_windows.go`, `internal/app/junk.go`, `rules/browsers.toml`



- **症状**：每次点击「立即清理」无条件弹出列满规则 ID 的技术确认框打断操作；而未写进 `browsers.toml` 的 Electron 桌面应用（Notion、Termius 等）运行时锁住缓存却不在询问列表中。

- **根因**：常规缓存清理套用了重型删除确认框；动态缓存目标缺少百毫秒级的锁句柄首样归属探测。

- **防护**：`FindRunningApps` 在后台 worker 上融合 `browsers.toml` 声明式进程与 `FindLockedCacheOwners`（8 路并发首锁抽样 + 合并 Restart Manager 会话，单会话含省略系统/自身锁或多应用时必须分桶复核，绝不张冠李戴）。无运行占用应用时零弹窗直接开清；检测到运行应用时弹出 `ConfirmCloseApps`（提供取消 / 跳过占用直接清理 / 关闭并清理，支持全选切换）。GUI 勾选应用先 `WM_CLOSE` 等待 4 秒，超时逐个复核身份后强制结束（持有 `Executables` 时按完整可执行路径精确匹配），未勾选或未退出应用的缓存跳过并取消勾选。CLI 默认排除，`--close-apps` 仅请求正常退出。

- **禁止回退**：不能恢复无占用时的智能清理确认弹窗或每行退出按钮；不能去掉 `ConfirmCloseApps` 的超时结束与保存工作提示；不能在存在省略系统/自身锁时跳过多应用分桶核实而把锁误归给旁路应用；不能把 CLI 扩大成强制结束；不能列出系统/其他用户/本程序进程树。

- **测试**：`TestOwnerProcessListsMustMatchBrowserRows`、`TestFindRunningAppsMergesDeclaredBrowsersAndLockedDesktopApps`、`TestFindLockedCacheOwnersAttributesSiblingAppAndExcludesCleanerTree`、`TestJunkCleanWithoutRunningOwnersCleansWithoutDialog`、`TestJunkCleanSkipsUncheckedRunningOwnerApps`、`TestJunkCleanSkipAndCleanButtonLeavesBusyCachesUnselected`、`TestJunkCleanQuitsCheckedOwnerAppsFirst`、`TestConfirmationListsRunningAppsAsToggles`、`TestExecuteJunkLeavesRunningOwnerCachesOutUnlessAskedToClose`。

---

## P122 Windows 已退出的祖先 PID 不能让正常应用永远无法关闭



Note: `2026-11-01-junk-close-owner-apps.md`
Paths: `internal/platform/cache_ancestry_windows.go`, `internal/platform/cache_release.go`



- **症状**：勾选关闭应用，实际没有退出；请求在发送前报 `process does not exist`，原来错误被忽略。

- **根因**：Windows 保留已退出创建者的 PID，逐 PID 查询祖先把正常缺失误当无法核验。

- **防护**：完整 Toolhelp 快照确认祖先已不在；快照失败、目标不在、循环/过深、本程序和其后代仍拒绝。真正结束前保留精确创建时间、映像、用户和关键进程校验。

- **禁止回退**：不能恢复逐 PID 打开所有祖先；不能将快照失败当空进程表；不能去掉目标身份或本程序后代保护。

- **测试**：`TestCacheOwnerAncestryAcceptsExitedParentsButRefusesCleanerTree`、`TestCleanupClosesWindowlessNativeProcess`。

---

## P123 并行独占删除必须排除自身硬链接句柄，且整轮共享并发上限



Note: `2026-11-01-bounded-parallel-cleaner.md`
Paths: `internal/cleaner/progress.go`, `internal/cleaner/cleaner_files.go`, `internal/platform/remove_windows.go`



- **症状**：大量小文件串行删除慢；简单并行后，硬链接被误报正在使用。

- **根因**：每个孩子重复打开父目录核验，枚举后重复取元数据；并发独占句柄会相互共享冲突。

- **防护**：Windows 递归删除整轮最多 8 路，SQLite 家族串行且作为同一任务；共享冲突通过与探测共用的全局写锁复核，等待自身句柄退出；父目录统一在删除前核验一次，子项逐个核验。Windows 目录元数据仍用 Lstat，与身份复核一致。

- **禁止回退**：不能每层各开 8 路、持槽等子槽、未等孩子完成就删父目录；不能拆散 SQLite 家族或放宽共享模式；不能把普通文件的枚举元数据复用直接套到 Windows 目录。

- **测试**：`TestCleanerParallelBudgetCoversNestedWorkAndDrains`、`TestRemoveFileExclusiveWaitsForOwnHardlinkProbe`、`TestRemoveFileExclusiveRefusesHeldFilesEvenWithShareDelete`、`TestCleanerRetainsNestedLiveSQLiteFamily`。

---

## P124 部分清理目标必须按 FailInfo 区分真实错误保留与活跃锁尾巴收起



Note: `2026-11-01-review-fixes.md`、`2026-11-01-junk-streamlined-clean-ux.md`
Paths: `internal/app/junk.go`, `internal/cli/cli.go`



- **症状**：按文件清理时 `report.Failed` 记录的是子文件路径（`cache\sub\file`），若只比对 `report.Failed` 会漏掉部分失败的父目录目标；反之若把仅剩活跃锁尾巴的缓存目录继续留在主列表并保持勾选，用户反复点击仍会撞锁。

- **根因**：叶子路径不等同于扫描目标根路径，且真实权限错误与活跃进程锁尾巴在后续用户动作上完全不同。

- **防护**：`applyJunkCleanResult` 依据 `report.FailInfo` 目标聚合（`core.Norm`）：含真实错误（非 `FailInUse`/`FailUnverified`）或 `Manual`/`SkippedItems` 的目标保留在主列表、按 `RemainingLive` 刷新剩余大小并取消勾选；完全成功或仅剩活跃锁尾巴的目标从当次扫描视图收起并取消勾选。

- **禁止回退**：不能退回只查 `report.Failed` 叶子路径而丢掉真实错误父目录或跳过 `RemainingLive` 更新；不能让尝试过的失败项继续保持勾选。

- **测试**：`TestJunkPartialLeafFailureCollapsesInUseTailAndKeepsRealError`，红绿证据见 Note。

---

## P125 Windows 活跃缓存清理中目录 mtime 跳变、并发自删与映射映像不能误报失败



Note: `2026-11-01-windows-active-cache-churn-false-failures.md`
Paths: `internal/cleaner/identity_windows.go`, `internal/platform/remove_windows.go`



- **症状**：清理 `go-build`、`npm-cache` 或活跃日志目录时，顶部红色失败面板报出大量 `未能删除` 或 `权限不足`，并对运行中的缓存二进制空跑 `takeown`/`icacls`。

- **根因**：① NTFS 删除子项会立即更新父目录 `mtime`，Windows `TargetIdentity.Recheck` 比较目录 `mtime` 导致自跳变拒删；② 活跃进程并发自删临时文件（`ErrNotExist`）、并发追加日志或末尾 `ERROR_DIR_NOT_EMPTY` 被记为 `FailOther`；③ 内存映射执行的 `.exe`/`.dll` 在 `SetFileInformationByHandle(FileDispositionInfo)` 阶段返回 `ERROR_ACCESS_DENIED` 而非 `ERROR_SHARING_VIOLATION`。

- **防护**：持有 `ObjectID` 强身份的 Windows 非链接目录在 `Recheck` 中只认 `ObjectID` 不看目录 `mtime`（普通文件仍严格校验 `mtime+length`）；枚举/删除中并发消失的文件记 `CleanSkipped`，活跃变动子文件与末尾非空目录记 `FailInUse`；`RemoveFileExclusive` 对无只读位的 `ERROR_ACCESS_DENIED` 用 `isMappedImageInUse` 识别映像映射锁并归一化为 `ERROR_SHARING_VIOLATION`。

- **禁止回退**：不能恢复对持有强身份的 Windows 目录比较 `mtime`；不能去掉普通文件的 `mtime+length` 复核或把所有 `ERROR_ACCESS_DENIED` 一律当占用（会废掉 P5 只读清理与 P6 Deny ACL 恢复）；子目录捕获身份必须用 `captureIdentityUsing` 获取完整 `ObjectID`。

- **测试**：`TestIdentityWindowsDirectoryChurnKeepsStableIdentity`、`TestCleanTargetsSurvivesDirectoryChurnAndVanishedFiles`、`TestRemoveFileExclusiveClassifiesMappedImageAsSharingViolation`，自然红绿证据见 Note。

---

## P126 不支持的清理平台必须返回用法错误 2，不能退化成运行时错误 1

Note: `2026-11-01-headless-core-cli.md`
Paths: `internal/cli/junk.go`

- **症状**：Linux CI 上 `junk clean --execute` 返回 1，测试期望 2；脚本无法区分“参数或平台不支持”与“运行时失败”。
- **根因**：平台判断分支直接返回 `ExitError`，与 CLI 退出码契约不一致。
- **防护**：`cleanupExecutionGate` 对非 Windows/macOS 的 `--execute` 返回 `ExitUsage`；预览与 `scan/plan` 不受影响。
- **禁止回退**：不能把该分支改回 `ExitError` 或 `ExitOK`；不能静默跳过执行。
- **测试**：`TestUnsupportedCleanupExecutionIsUsageError`，红绿证据见 Note。

---

## P127 磁盘透镜的大目录必须虚拟化，全选必须批量更新选择

Note: `2026-11-01-disk-lens-virtual-list.md`
Paths: `internal/diskindex/disk_selection.go`, `internal/ui/disk_page.go`

- **症状**：进入含 2643 项的缓存目录后，滚动明显掉帧；点表头全选要卡几秒才显示选中。
- **根因**：`ui.Scroll` 每帧构建全部 `s.Rows` 的复选框/按钮/tooltip；`DiskSelectionState.Set` 每选一行都扫描全部已选项清理父子覆盖，全选是 O(n²)。
- **防护**：行列表用 `ui.List` 只构建视口行，行 key 用 `Node.Idx`；全选收集当前视图可选行后调用 `SetMany`，批量更新后统一清理祖先覆盖与无主排除项。
- **禁止回退**：不能把磁盘行列表退回 `ui.Scroll` 全量遍历；不能让 `SetViewSelected` 退回逐行 `Set`；不能为性能改变“最近显式选择优先”的父子覆盖语义——`SetMany` 收尾不能把“有已选祖先”的选择项一律删掉，排除项之下的重新勾选必须保留。
- **测试**：`TestDiskPageVirtualizesLargeFolderRows`、`TestDiskSelectionSetManyMatchesIndividualSets`、`TestDiskSelectionSetManyKeepsReinclusionUnderExclusion`，红绿证据见 Note。

---

## P128 其余大列表同样必须虚拟化，清理后的逐项检查与合并重叠判定不能留在主线程

Note: `2026-11-01-ui-list-virtualization.md`
Paths: `internal/app/root.go`, `internal/core/scanner.go`, `internal/ui/declutter_page.go`, `internal/ui/dev_env_page.go`

- **症状**：Declutter、Dev Env 包列表、应用残留和 Leftover 面板结果集上千时滚动掉帧；清理完成后的列表修剪与磁盘透镜确认框会卡住；大扫描收尾的合并阶段也会停一下。
- **根因**：这些页面用 `ui.Scroll` 每帧构建全部行；`pruneDeclutter` 在主线程逐项 `os.Stat`；`RequestDeleteSelected` 在主线程递归解析排除项；`MergeDiscovered` 用「发现项 × 固定项」的 `atOrUnder` 双层循环。
- **防护**：首层列表统一用 `ui.List`，行 key 必须非空且唯一（没有稳定唯一字段时用默认行索引）；`pruneDeclutter` 在 worker 里 stat、主线程只接收 `gone`；`RequestDeleteSelected` 在 worker 里解析目标；`MergeDiscovered` 用固定路径集合 + 边界前缀集合做哈希查找。
- **禁止回退**：不能把这些大列表退回 `ui.Scroll` 全量构建；不能把 `os.Stat` 或目录递归放回主线程（与 P77 一致）；不能把 `MergeDiscovered` 的重叠判定改回双层 `atOrUnder` 扫描；不能放宽「勾选 + 未失败 + 确实不在」三条摘除条件。
- **测试**：`TestDeclutterListsVirtualizeLargeResultSets`、`TestDevEnvPackageListVirtualizesLargeInventory`、`TestPruneDeclutterKeepsFailedRows`、`TestSelectedDiskDeleteResolvesTargetsOnWorkerBeforeConfirming`、`TestMergeDiscoveredOverlapCoversBothDirectionsAtPathBoundaries`，红绿证据见 Note。

---

## P129 磁盘透镜批量删除：已消失的行跳过，未知身份仍整批拒绝

Note: `2026-11-01-disk-delete-vanished-rows.md`
Paths: `internal/app/root.go`

- **症状**：在 Temp 目录全选后删除，提示「无法冻结目标身份；未删除。」，一项都没删。
- **根因**：索引落后于磁盘，高频变动目录里总有扫描后已被删除的行；`requestDiskDelete` 只要有一项拿不到身份就整批返回。逐项冻结身份和删除后的逐项 stat 剪枝都在主线程上执行；确认框的释放大小还把已消失项算了进去。
- **防护**：`captureDiskTargets` 在 worker 里逐项冻结；只有 `Lstat` 确认 `ErrNotExist` 的路径进 `gone`（不授权删除，只从索引移除），存在但拿不到身份的路径整批拒绝。释放大小只累加真实目标；`pruneDiskPaths` 在 worker 里 stat，主线程 `applyDiskPrune` 只改内存索引。
- **禁止回退**：不能把「拿不到身份」一律当成可跳过（与 P37 一致：未知身份 fail closed）；不能为了能删掉而去掉身份或改成无身份删除；不能把逐项身份冻结或剪枝 stat 放回主线程；确认框大小不能改回选中总量。
- **测试**：`TestSelectedDiskDeleteSkipsRowsAlreadyGoneFromDisk`、`TestCaptureDiskTargetsSeparatesGoneFromUnfreezable`、`TestDiskDeletePrunesTreeAndKeepsPosition`，红绿证据见 Note。

---

## P130 整理页分组：展开状态不能置 nil，重复文件不能整组删除，取消不能显示 context canceled

Note: `2026-11-01-declutter-group-safety-and-cancel.md`
Paths: `internal/app/declutter.go`, `internal/app/root.go`

- **症状**：相似照片清理后点「展开」整页崩溃；重复文件可以把所有副本一起移入废纸篓；取消扫描后状态栏显示英文 `context canceled`。
- **根因**：剪枝把 `ExpandedPhotoGroups` 置 nil，`TogglePhotoGroup` 写 nil map；清理入口不检查分组是否全选；`failure` 原样输出 `err.Error()`。
- **防护**：展开状态重置为空 map，重扫经 `setDeclutterPhotos`；`requestDeclutterClean` 拒绝全选的重复文件组，相似照片整组勾选在确认框警告；`failure` 对 `context.Canceled` 显示本地化「已取消。」。
- **禁止回退**：不能把 `ExpandedPhotoGroups` 再置为 nil；不能去掉重复文件整组拒绝或改成只警告；不能让取消重新显示原始错误串。
- **测试**：`TestPhotoGroupExpandWorksAfterPruneAndRescan`、`TestDuplicateCleanRefusesGroupWithEveryCopySelected`、`TestPhotoCleanWarnsWhenWholeGroupSelected`、`TestCancelledReadOnlyJobShowsLocalizedStatus`，红绿证据见 Note。

---

## P131 磁盘透镜的勾选动作只刷新选择状态，不能重建全部行

Note: `2026-11-01-disk-selection-refresh.md`
Paths: `internal/app/root.go`, `internal/diskindex/disk_selection.go`, `internal/cleaner/safety.go`

- **症状**：7400 项的目录里每点一次复选框约 55 ms，全选约 60 ms，连续点击发黏。
- **根因**：勾选后调用 `rebuildDisk`，对每一行重跑保护、白名单、覆盖检查和祖先遍历，而勾选不会改变这些结果。
- **防护**：单击勾选、全选和清空走 `refreshDiskSelection`，只更新 `Selected`、计数和表头；同目录行用 `ChildSelected` 共享父目录状态。
- **禁止回退**：不能让选择动作重新调用 `rebuildDisk`；不能让 `ChildSelected` 跳过排除项检查（必须与 `IsSelected` 逐节点一致）。
- **测试**：`TestDiskSelectionActionsRefreshRowsWithoutRebuilding`、`TestDiskSelectionChildSelectedMatchesAncestorWalk`，红绿证据见 Note。

---

## P132 冗余整理必须固定移入废纸篓

Note: `2026-11-01-declutter-trash-and-verified-duplicates.md`
Paths: `internal/core/declutter.go`

- **症状**：冗余整理确认框和结果都说「移入废纸篓，可恢复」，文件却被永久删除。
- **根因**：`requestArbitraryClean` 对所有调用方读取全局 `DeleteToRecycleBin`，默认关闭；Rust 参照对整理固定用 `RecycleBin`。
- **防护**：`action == "declutter"` 时处置固定为 `RecycleBin`；磁盘透镜仍跟随设置。
- **禁止回退**：不能让冗余整理重新跟随全局设置；测试不能为了「看到释放字节」改成真实执行。
- **测试**：`TestDeclutterCleanAlwaysUsesTrashWhileDiskLensFollowsSetting`，红绿证据见 Note。

---

## P133 大于 2 MiB 的重复文件必须全文校验后才能分组预选

Note: `2026-11-01-declutter-trash-and-verified-duplicates.md`
Paths: `internal/core/declutter.go`

- **症状**：两个只差一个字节的 4 MiB 文件被当作重复，其中一个默认勾选待清理。
- **根因**：参照哈希在 2 MiB 以上只采样五个 16 KiB 区域。
- **防护**：采样哈希只做候选；超过 2 MiB 的候选组按全文 SHA-256 拆分，只保留完全相同的集合；拆分时组 ID 加 `-N`。
- **禁止回退**：不能去掉全文校验，或把「读不完整」的文件放进重复组；未拆分的组 ID 必须保持参照格式。
- **测试**：`TestDuplicateScanVerifiesFullContentAboveTwoMiB`、`TestDuplicateScanTwoMiBBoundaryMatchesRust`，红绿证据见 Note。

---

## P134 剪枝改树前必须等搜索读者退出；可用空间只能从系统读取

Note: `2026-11-01-disk-prune-search-reader-and-space.md`
Paths: `internal/app/disk.go`

- **症状**：race 检测报告剪枝与文件搜索并发读写同一棵树；移入回收站后可用空间凭空增加。
- **根因**：剪枝只发取消信号就原地改树，搜索不受 `busy()` 限制；剪枝把消失节点的大小加到可用空间。
- **防护**：`pruneDiskPaths` 先 `holdSearch`，worker 等读者退出，新搜索暂停到 `releaseSearch`；每轮搜索把上一轮的完成通道串进自己的退出，等最新一轮即等全部旧读者；剪枝是 mutation 任务，取消也会收尾；可用空间由 worker 调 `volumeSpace` 读取，失败保持原值。
- **禁止回退**：不能在 UI 线程等待搜索；不能跳过等待或暂停直接改树；不能让新搜索直接覆盖 `searchDone` 而不串联上一轮；不能再按摘除体积推算可用空间；不能绕过 `pruneDiskPaths` 直接调用 `applyDiskPrune`。
- **测试**：`TestDiskPruneWaitsForSearchReaderAndHoldsNewSearches`、`TestDiskPruneWaitsForEveryEarlierSearchReader`、`TestDiskPruneTakesFreeSpaceFromSystemNotFromPrunedSizes`，红绿证据见 Note。

---

## P135 开发环境移除后总量与父环境必须跟着变，并在后台重新测量

Note: `2026-11-01-dev-removal-totals.md`
Paths: `internal/app/apps.go`

- **症状**：移除开发环境或包后，逻辑容量、可释放容量、父环境大小与包数仍显示旧值。
- **根因**：移除后刻意不重扫，`dropRemovedDevAssets` 只删行。
- **防护**：立即按独占字节扣减并更新父环境；随后 `remeasureDev` 后台重新测量剩余资产，代次或资产列表变化时丢弃结果。
- **禁止回退**：不能只删行不改统计；不能把立即记账当成精确值而去掉后台测量；后台测量不能变成 busy 任务或覆盖更新的扫描结果。
- **测试**：`TestDevRemovalKeepsTotalsAndParentInStep`，红绿证据见 Note。

---

## P136 磁盘透镜全盘大文件不能展示系统保护项；walk 不能跨进 APFS 辅助卷

Note: `2026-11-05-disk-lens-system-volumes.md`
Paths: `internal/app/root.go`, `internal/diskindex/disk_tree.go`, `internal/cleaner/safety.go`, `internal/platform/disk_walk.go`

- **症状**：全盘大文件榜被 Preboot、swap、sleepimage 占满，全是「系统保护项目」；`/Volumes/Recovery/...` 甚至带删除按钮。
- **根因**：根卷 walk 只跳过 `/System/Volumes/Data` 和伪根，Preboot/VM 和 `/Volumes` 下的其它挂载被收进 Macintosh HD 树。大文件榜没有 macOS 对等的 `hiddenNTFSMetadata`，保护判断只关删除。`/Volumes/Recovery` 不在 `macPrefixes` 里。
- **防护**：walk 跳过 `/System/Volumes` 整棵和 `/Volumes` 挂载目录；刷新用 `DiskWalkIgnoredPath(path, mount)`（根卷忽略 `/Volumes/*`，外接盘仍索引自己的内容）。`LargestFiles` 在 top-N 堆内按文件名和打标目录的 parent 上溯跳过，不能先取 200 再滤，也不能对每个候选调用 `IsProtected`/`PathOf`。darwin 把 `/Volumes/{recovery,preboot,update,vm}` 标保护。目录树仍显示 `/System` 和 sleepimage。
- **禁止回退**：不能为了「空间诚实」把保护文件重新放进全盘大文件；不能在堆外过滤 top-N；不能把 `IsProtected`（含 worktree `Lstat`）放回大文件热路径；不能按 `/Volumes/` 前缀无条件忽略（会打掉外接盘索引）；不能从索引里砍掉整个 `/System` 或 `/private/var/vm` 来代替大文件过滤。
- **测试**：`TestDiskWalkMirrorPruningAndDatalessCoverage`、`TestDiskWalkHelperVolumesAndMountsSkipped`、`TestLargestFilesSkipsProtectedWithoutStarvingTheList`、`TestLargestFilesHidesWhitelistSubtreeNotLocalSystemName`、`TestLargestFilesHidesMacPrefixSubtrees`、`TestMacSafetyPolicy`、`TestRebuildDiskLargestFilesOmitsProtected`，红绿证据见 Note。

---

## P137 Windows 大文件榜不能把安装/ servicing 目录当普通可删大文件

Note: `2026-11-28-windows-ui-polish.md`
Paths: `internal/cleaner/safety.go`, `internal/diskindex/disk_tree.go`, `internal/app/disk.go`

- **症状**：Windows「全盘大文件」把 `Program Files` 下的应用资源、`Windows\Installer` 补丁缓存、`Windows\SoftwareDistribution` 更新缓存列成普通大文件，并给出同样的 Delete 按钮；窄窗口还会把密集布局挤坏。
- **根因**：中央保护位只保护若干精确系统根和 `Windows` 的关键子树，安装/ servicing 目录的子文件没有单独的「系统管理位置」分类；大文件榜的 Windows 隐藏目录也只覆盖部分 `Windows` 子树。
- **防护**：`core.IsSystemManagedLocation` 单点识别 `Program Files` / `Program Files (x86)` 子树与 `Windows\Installer` / `Windows\SoftwareDistribution`；Disk Lens 行据此标保护并撤掉任意删除授权，`LargestFiles` 的隐藏目录集合按父链跳过这些子树，不能在堆外过滤或在大文件热路径逐项跑 `IsProtected`/`PathOf`。窗口最小尺寸保持 1000×700。
- **禁止回退**：不要把 `Program Files` 子文件重新交给 Disk Lens 裸删；不要为了开放卸载/包管理通道而改 `IsProtected` 总开关；不要在视图里复制第二份系统路径黑名单；不要把最小窗口尺寸撤掉而不先完成响应式重构。
- **测试**：`TestWindowsSafetyPolicy`、`TestLargestFilesHidesWindowsManagedSubtrees`，红绿证据见 Note。

---

## P138 Windows 系统日志和崩溃转储是诊断证据，不能默认永久删除

Note: `2026-11-28-smart-clean-default-diagnostics.md`
Paths: `internal/core/scan_providers.go`, `internal/ui/junk.go`, `internal/ui/junk_i18n.go`, `rules/engine.toml`, `rules/windows.toml`

- **症状**：`C:\Windows\Logs` 与 `%LOCALAPPDATA%\CrashDumps` 在智能清理推荐项里默认勾选，确认后被永久删除。
- **根因**：Windows 规则把两类诊断证据标成 `recommended = true`；`D3DSCache` 又错归 Logs，掩盖了“缓存”和“诊断证据”的边界。
- **防护**：`Windows\Logs` 与 `CrashDumps` 仍展示但 `recommended = false`；`Logs` 类别为 `caution`；`D3DSCache` 归 `UserCache` 并可默认勾选。
- **禁止回退**：不能只改类别策略而保留逐 target 的 `recommended = true`（默认勾选单位是 target）；不能隐藏这些目标（用户仍可手动选择）；不能把崩溃转储、`.etl`/CBS/DISM 诊断现场当成可重建缓存；不能把着色器缓存重新归到日志类别。
- **测试**：`TestWindowsDiagnosticTargetsAreManualAndShaderCacheIsUserCache`、`TestJunkPageExclusionsFailuresAndLocalization`，红绿证据见 Note。

---

## P139 微信、QQ 只能清缓存叶子，聊天数据不能进智能清理，Mac 容器要先有完全磁盘访问

Note: `2026-11-28-chat-app-cache-leaves.md`
Paths: `rules/windows.toml`, `rules/macos.toml`, `internal/core/rule_paths.go`

- **症状**（预防）：网上大量教程把 `xwechat_files\<wxid>\msg`、`WeChat Files\...\FileStorage\Image|Video|File`、`Tencent Files\...\FileRecv`、`nt_data` 说成「可清理」，照搬会永久删掉用户收到的图片和文件，旧的再也下载不回来；删 `db_storage` / `Msg` / `nt_db` 就是删聊天记录。
- **根因**：聊天应用把可重建缓存和用户数据放在同一棵目录下，目录名（`cache`、`Image`）不能说明能不能重建。
- **防护**：Windows 只收 `%APPDATA%\Tencent\xwechat\radium\web\profiles\*\{Cache,Code Cache,GPUCache}`（`rules/windows.toml`）和 Electron 签名探测出的 `%APPDATA%\QQ\{Cache,Code Cache}`；macOS 只收微信容器里的 `radium/web/profiles/*/Cache`、`app_data/log` 与不预选的 `.wxapplet/WMPF`，且锚在只有完全磁盘访问时才存在的 `app_containers` 根上；测试用含聊天库、收到的文件、登录态的完整目录树断言只有这五个叶子成为目标。
- **禁止回退**：不能把任何 profile 整目录、`xwechat_files`、`WeChat Files`、`Tencent Files`、`%APPDATA%\Tencent` 整目录加进智能清理；不能凭社区文章或目录名新增微信/QQ 目标，必须先有实测清单并把同级状态目录写进测试反例；不能为通过测试缩小它的反例集合。
- **macOS 容器**：不能让任何规则或扫描在没有完全磁盘访问时读 `~/Library/Containers`（会弹「访问其他 App 的数据」）；不能把 `app_containers` 根改成无条件给出。
- **测试**：`TestWindowsChatAppTargetsAreOnlyCacheLeaves`、`TestMacWeChatContainerTargetsNeedFullDiskAccessAndStayOnCaches`、`TestContainerRootFollowsFullDiskAccess`，红绿证据见 Note。

## P140 Windows 厂商配置项反查不能因单条值命中就整键删除共享注册表键

Note: `2026-11-28-windows-shared-vendor-regkey.md`
Paths: `internal/residuals/apps_residual_windows_registry.go`, `internal/residuals/apps_residual_windows_policy.go`, `internal/platform/apps_residual_windows.go`

- **症状**：卸载「腾讯移动应用引擎」后，`HKCU\Software\AMD\HKIDs` 被标为「确定 · 厂商配置项」并默认勾选待整键删除；该键实际是 AMD 显卡驱动记录本机二十余个系统与第三方进程的共享表。
- **根因**：`scanWindowsResidualRegistry` 在 `SOFTWARE` 前两级子键做值文本反查时，只要任意一条值包含安装路径就整键标 `ResidualVendorRegKey`（`Certain`），既不排除系统/跨应用硬件共享命名空间，也不检验键内是否包含其他外部程序路径或同厂商兄弟子键；`mentions` 亦缺少路径边界校验。
- **防护**：`windowsPathMentions` 校验安装路径起止边界；`windowsResidualBlockedVendorNamespace` 跳过系统根与非当前应用拥有的跨应用硬件/平台根；`windowsRegistryKeyHasForeignProgram` 拒绝包含外部程序/系统路径或多外部根的共享键；`SOFTWARE` 一级键只有确认没有子键才允许按值反查整键认领，枚举失败不等于没有子键；路径结束边界不含空格。
- **禁止回退**：不能把 `mentions` 改回裸 `strings.Contains`；不能退回「任意值命中安装路径即整键 `Certain`」；不能只靠单条 `HKIDs` 黑名单替代外部程序路径与多产品父键检测；不能在卸载厂商自身产品时绕过 `windowsRegistryKeyHasForeignProgram`；不能改回「判断父键是否共享再整键认领」（发布者名对不上、兄弟子键不记路径或记在更深层、子键读不出，都会漏）；不能把空格加回路径结束边界。
- **测试**：`TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys`、`TestWindowsResidualNamePolicy`、`TestWindowsResidualRegistryRoutesAndViews`，自然红绿证据见 Note。

## P141 Windows 残留归属不能把 basename / 单词名的 substring 当证据

Note: `2026-11-28-windows-residual-ownership-evidence.md`
Paths: `internal/residuals/apps_residual_windows_policy.go`, `rules/residual-windows.toml`

- **症状**：Factory 卸载后的「可能」残留列出 `MicrosoftEdgeUpdateTaskMachine*`、`CCleaner Update`、Opera 自动更新任务和 `Program Files (x86)\FormatFactory`。
- **根因**：Squirrel 卸载器名 `Update.exe` 被收进应用证据后，计划任务 XML 用纯 substring 匹配；`MicrosoftEdgeUpdate.exe`、`CCUpdate.exe`、`opera_autoupdate.exe` 都包含连续的 `update.exe`。同时单词应用名 `Factory` 在归一化后是 `FormatFactory` 的子串，Program Files 根又在残留数据根内。
- **防护**：可执行文件证据必须命中完整 basename 边界；`update.exe`/`setup.exe`/`unins000.exe` 等通用安装/更新程序名在 `residual-windows` 规则的 `generic_executable_names` 中，不能单独证明归属。单词应用名正向匹配更长的 concatenated brand 时必须有分隔词边界。安装目录路径仍是确定证据。
- **禁止回退**：不能为了多扫到残留恢复 `strings.Contains(text, exe)`；不能把 `update.exe` 这类通用 basename 重新放进弱证据；不能把 `Factory`/`FormatFactory` 这种 concatenated brand 匹配当成同一产品；不能误删真实的 `The San Francisco AI Factory, Inc` 开始菜单空目录证据。
- **测试**：`TestWindowsResidualSingleWordNameNeedsTokenBoundary`、`TestWindowsResidualExeEvidenceRequiresExactNonGenericBasename`、`TestWindowsResidualFactoryDoesNotClaimFormatFactoryOrUpdaterTasks`，红绿和实机证据见 Note。

## P142 Windows Installer 产品枚举在损坏登记机器上会间歇返回 ERROR_INVALID_PARAMETER，不能碰到非零就停

Note: `2026-11-30-msi-suite-recovery-uninstall.md`
Paths: `internal/platform/msi_windows.go`

- **症状**：枚举本机 MSI 产品时，同一进程多次运行的结果数在 63/124/317/498 之间随机变化；中途某个索引返回 87（`ERROR_INVALID_PARAMETER`），枚举提前终止，套件组件静默消失，恢复卸载入口根本不出现。
- **根因**：老旧、半损坏的 MSI 登记（正是 VS2012 套件恢复要处理的场景）会让 `MsiEnumProductsW`/`MsiEnumProductsExW` 的按索引枚举在随机位置失败；单槽失败不代表枚举结束，真正的结束只有 259（`ERROR_NO_MORE_ITEMS`）。
- **防护**：`ReadMSIProducts` 只在收到 `ERROR_NO_MORE_ITEMS` 时认为枚举完整；中途其他错误整轮重启枚举，最多 4 轮，实测稳定收敛到完整清单。输出缓冲大于文档的 39 字符（用 64）。
- **禁止回退**：不能把重试改成「遇到第一个错误就采用部分清单」——部分清单会让套件聚合静默漏组件，比枚举失败更隐蔽；不能改用 `MsiEnumProductsExW` 指望它免疫（实测同样间歇失败）；不能把缓冲区缩回精确的 39。
- **测试**：套件聚合与执行器行为由 Note 绑定的 focused 测试锁住；枚举重试本身的稳定性依赖真实损坏登记机器，无法在小数据 fixture 上复现。

## P143 Burn 链式 MSI 直卸不带 IGNOREDEPENDENCIES=ALL 会得到退出码 0 的假卸载

Note: `2026-11-30-msi-noop-uninstall-ignoredependencies.md`
Paths: `internal/residuals/apps_suite_uninstall.go`

- **症状**：恢复卸载 VS2012 组件，`msiexec /x` 退出码 0、事件日志写「删除成功或错误状态: 0」，两分钟后产品登记仍完整存在，什么都被没卸。
- **根因**：VS2012 这类 WiX Burn 链式包内置 `CA_BlockDirectInstall`/`WixDependencyCheck` 防直卸自定义动作；脱离 bundle 直卸时动作序列在 `WixDependencyCheck` 处中止，根本不执行任何删除动作，但引擎照样返回 0 并写成功事件。
- **防护**：套件恢复卸载的 msiexec 参数固定携带 `IGNOREDEPENDENCIES=ALL`；每步后的 Windows Installer 状态核验是核心正确性依赖，不是额外保险。
- **禁止回退**：不能把该属性当作「激进选项」删掉或做成可关；不能改成「先试不带、失败再带」（每次白等 2 分钟核验超时且产生虚假事务）；不能因此把共享运行库纳入直卸范围——属性只作用于 profile 归组的核心套件产品。
- **测试**：`TestSuiteRecoveryPassesIgnoreDependenciesToMsiexec`，自然红绿证据见 Note。

## P144 版本家族共享目录必须按代际证据归属，剥版本号的目录匹配会认领其他版本

Note: `2026-11-30-windows-residual-family-generation.md`
Paths: `internal/residuals/apps_residual_windows_files.go`, `internal/residuals/apps_residual_windows_policy.go`

- **症状**：VS2012 残留扫描把 `C:\Program Files\Microsoft Visual Studio`（内容仅 VS2022 的 `2022`）和 `C:\Program Files (x86)\Microsoft Visual Studio`（`2022`/`Installer`/`Shared`）标为「确定」待清理。
- **根因**：显示名剥掉版本号得到家族 token「Microsoft Visual Studio」，精确与模糊两条目录匹配都把它当残留证据；去重的覆盖规则又让被误认领的父目录遮蔽了真正属于本品的 `11.0` 子目录。
- **防护**：`pushFamilyDirectory` 对名字命中的目录先看代际标记子目录（点分数字或四位年份）；有任何代际标记时父目录永不为残留，只有匹配本品代际（Version 的 major.minor + 名称年份）的子目录才继承原置信度推送。精确 shortToken 与模糊枚举两条路径都过同一闸门。
- **禁止回退**：不能把家族目录改回直接推送或仅降置信度（遮蔽问题依旧在）；不能只修精确路径放过模糊枚举（同一容器会以「可能」级复活并再次遮蔽子目录）；不能为修此问题给无代际标记的目录加新限制（单实例应用依赖原行为）。
- **测试**：`TestWindowsResidualFamilyDirectoryFollowsGenerationEvidence`，真机与 fixture 红绿证据见 Note。

## P145 套件成员的版本号自成谱系，用宿主版本前缀过滤会把卫星漏成永久残留

Note: `2026-11-30-suite-satellite-uninstall.md`
Paths: `internal/residuals/apps_suite.go`

- **症状**：VS2012 核心全部卸载后，`NuGet - Visual Studio 2012`（2.x）、`WCF Data Services Tools`（5.x）、`SQL Server Compact 的 VS2012 工具`（4.x）、`PreEmptive Analytics`（发布者甚至不是微软）仍登记在册——宿主已死，它们永远滞留。
- **根因**：套件归组只认「发布者 + 版本前缀 11.」，但卫星产品的版本号属于卫星自己的谱系，与宿主版本无关；名称里的代际标记（`visual studio 2012`/`visual studio 11`）才是它们的归组证据。
- **防护**：卫星档独立证据链——发布者一致 + 名称含代际专属子串，或人工审计的 satellite rule；卫星在卸载序列中排在核心之前，走同一验证路径；残留扫描时家族成员仍在册则安装树降 Possible。
- **禁止回退**：不能为抓卫星放宽核心版本前缀（会把不想关产品拖进强制序列）；代际 token 必须是代际专属子串（`visual studio` 裸词会误中 2013/2022 代）；共享运行时（SQL Compact 本体、VC++ runtime）永不进 satellite 名单；卫星版本号不能参与套件版本显示。
- **测试**：`TestVisualStudio2012SuiteGroupsGenerationAndCuratedSatellites`、`TestSuiteRecoveryUninstallsSatellitesBeforeCore`、`TestSuiteInstallTreeDemotedWhileFamilyProductsRegistered`，红绿证据见 Note。

## P146 MSI 登记剥离只能由类型化死亡证据开门，且绝不碰共享组件反向引用

Note: `2026-11-30-msi-registration-strip.md`
Paths: `internal/residuals/apps_suite_strip.go`, `internal/residuals/apps_suite_uninstall.go`

- **症状**：VS2012 时代卫星（WCF Data Services Tools）官方卸载证实死亡（1706 索要消失的原源 + 1725 提交失败），若无出路就是永久残留；若删文件/删登记兜底则违背核心原则。
- **根因**：宿主先卸、原源丢失、安装半毁三者叠加后 MSI 官方通道结构性死亡；同时字母序执行让死卫星永久阻断后面的健康卫星。
- **防护**：剥离三门禁（类型化死亡证据 + 实时 profile 认领复核 + 仍在册）；范围仅产品自身 UserData 树与 ARP 键；剥离后验证枚举遗忘。执行器：卫星失败记录证据后继续、死亡产品跳过、核心失败即停。
- **禁止回退**：不能无证据剥离（那就是静默兜底）；不能碰 `Components` 反向引用（跨产品共享，误删破坏健康安装）；不能删文件（文件归残留扫描）；不能让卫星失败阻断健康卫星（卫星相互独立，与核心链不同）；重试序列不能重新尝试已有死亡证据的产品。
- **测试**：`TestStripDeadMSIProduct*` 四条 + `TestSuiteRecoverySatelliteFailureRecordsEvidenceAndContinues` 等三条，红绿证据见 Note。

## P147 规则引用构造会深拷贝整个规则包，逐项热路径上绝不能无条件先构造再覆盖

Note: `2026-11-30-residual-plan-rule-clone.md`
Paths: `internal/residuals/apps_residual_clean_windows_policy.go`, `internal/core/plan_rule.go`

- **症状**：1267 项残留清理逐项肉眼可见地蠕动，但原生操作（注册表/文件）实测都在微秒级——慢得毫无道理。
- **根因**：`NewRuleRef` 对未捕获快照用 json.Marshal+Unmarshal 深拷贝整个规则包。`rule := EngineRuleRef(); if item.Rule != nil { rule = *item.Rule }` 这种「先构造再覆盖」写法让每项白付一次全包克隆（3489 次分配），行为上完全不可见，只能从零分配计数或 pprof 发现。
- **防护**：`windowsResidualCleanPlan` 用惰性分支，item 带 Rule 时零克隆；回归测试用分配数阈值（<=100）锁定，行为测试抓不住这种浪费。
- **禁止回退**：不能恢复「先构造 EngineRuleRef 再按条件覆盖」的写法（即使在只执行一次的路径上开销不大，模式会被复制到热路径）；新增 per-item/per-target 路径构造规则引用前必须先查 item/target 是否已携带。
- **测试**：`TestWindowsResidualCleanPlanReusesItemRuleWithoutClone`，红绿证据见 Note。

## P148 卷级硬链接存在性在 NTFS 上永远为真，不能作为剪枝不确定性的证据

Note: `2026-11-30-prune-stale-hardlink-proof.md`
Paths: `internal/diskindex/disk_tree.go`, `internal/app/disk.go`

- **症状**：磁盘透镜每删一个文件都弹「索引可能已过期请重新扫描」，重扫后下次删除又弹。
- **根因**：v7 缓存树不存硬链接关联，`pruneMayAffectHardLinks` 退化为卷级悲观检查；WinSxS 让每个真实 NTFS 卷永远有硬链接，fallback 恒真——它表达的是无知不是不确定。
- **防护**：不确定性只能由删除时探测证据（`PruneProof`）或树内精确关联（extraParents）建立；探测用 `FileHasMultipleLinks` 只覆盖独立文件目标，目录内容的有界误差静默接受。
- **禁止回退**：不能恢复「卷上有硬链接则剪枝不可信」的fallback（它对所有真实删除恒触发，纯噪音）；不能把目录目标也纳入预探测（成本与误差不成比例）；不能把 Unknown 证据静默化而不评估垃圾清理流的大规模删除场景。
- **测试**：`TestDiskIndexPruneProofGovernsV7Uncertainty`，红绿证据见 Note。

---

## P149 服务退出证据只能放宽它自己的数据库保护

Note: `2026-11-02-btm-agent-bootout-relaxes-database-guard.md`
Paths: `internal/residuals/apps_residual_clean_darwin.go`, `internal/residuals/apps_residual_clean_macos.go`, `internal/residuals/apps_residual_scan_macos.go`, `internal/cleaner/database_guard.go`

- **症状**：按应用扫描中只停止 A 的后台服务，却连带放宽厂商前缀匹配到的 B 的新鲜数据库保护。
- **根因**：按应用残留没有逐项 owner，批次中任意 bootout 被误当成所有写入者都已退出。
- **防护**：必须是 Certain + 独立确认的精确 OwnerBundleID + 同名服务成功卸载；Possible、无 owner、仅父/子标签和失败的 bootout 均不能放宽。实时占用未知仍拒绝。
- **禁止回退**：不能恢复批次共享放宽；不能把厂商猜测设成 Certain 或默认勾选来修复可用性；不能把 stopped updater 当成其他 helper 或主应用已停止的证明。

## P150 Windows 残留扫描与清理绝不能认领、停止或删除指向系统目录/宿主的 Windows 服务

Note: `2026-12-02-windows-system-service-protection.md`
Paths: `internal/residuals/apps_residual_windows_registry.go`, `internal/platform/apps_residual_clean_windows_policy.go`, `internal/platform/apps_residual_clean_windows.go`

- **规则**：`service_keys` 扫描与 `DeleteRegistry`/`StopService` 执行前都必须通过 `IsProtectedWindowsServiceImage` 检查服务 `ImagePath` 与 `Parameters\ServiceDll` 的原始值和展开值。以提取并归一化的镜像路径判断系统位置，命中系统目录或 `svchost.exe` 等系统宿主的服务一律拒绝。以展开后的可执行文件路径判断确定归属。执行前仅把明确不存在的键或值视为缺失，其余查询错误一律拒绝，单条值删除（如 `FirewallRules`）仍放行。
- **禁止回退**：不能只匹配 `\windows\system32\` 字样、跳过盘符绝对路径的 `..` 归一化、把命令行参数当归属证据或吞掉注册表值读取错误。不能撤掉 `DeleteRegistry`/`StopService` 层的守卫（`RegDeleteTreeW` 遇父键 ACL 失败时会先把 `Parameters` 子键删残，直接打坏 `LicenseManager` 等系统服务）。不能改回服务名黑名单。

## P151 Windows 残留不得整项删除共享环境变量、系统注册表根键或共享容器目录

Note: `2026-12-02-windows-residual-shared-infrastructure.md`
Paths: `internal/cleaner/safety.go`, `internal/residuals/apps_residual_windows_registry.go`, `internal/residuals/apps_residual_windows_files.go`, `internal/residuals/apps_residual_clean_windows_policy.go`, `internal/platform/apps_residual_clean_windows_policy.go`, `internal/platform/apps_residual_clean_windows.go`, `rules/residual-windows.toml`

- **规则**：`HKCU\Environment` 中的系统/共享变量（`Path`/`TEMP`/`PATHEXT` 等）及含外部段的分号列表变量绝不能整条删除；`SOFTWARE` 直接与模糊配置匹配均须过 `windowsResidualBlockedVendorNamespace`，删除层硬拒绝系统根键/共享锚点键与 `\Microsoft\Windows\` 任务；`safety.go` 保护 `Local\Programs`、`Local\Packages`、`Common Files`、`WindowsApps`、`Windows\Installer` 本身及系统内置 `Program Files` 目录；`ResidualUninstallerLeftover` 须确认父目录归属且尊重 `suiteFamilyInstalled`；`App Paths` 默认值非空指向外部目录时绝不凭 exe 名抢删。
- **禁止回退**：不能用 EXE 同名认领环境变量中的外部段，或跳过删除前的注册表值复核。不能用 Run 参数认领自启动项。不能把 `IsProtectedWindowsRegistryKey` / `IsProtectedWindowsRegistryValue` / `IsProtectedWindowsTask` 从平台删除层撤掉。不能仅凭卸载器父目录的名称或 GUID 认领整个目录，或把选中文件的进程终止范围扩大到父目录。不能把 `App Paths` 改回无条件 `|| contains(c.exes)`。

## P152 macOS 系统服务残留必须先证明精确归属，再 bootout 后删除

Note: `2026-12-08-macos-runtime-service-residual.md`
Paths: `internal/residuals/apps_residual_services_macos.go`, `internal/residuals/apps_residual_scan_macos.go`, `internal/residuals/apps_orphans.go`, `internal/residuals/apps_orphans_darwin.go`, `internal/residuals/apps_residual_clean_darwin.go`, `internal/platform/residual_launch_service_darwin.go`, `internal/platform/apps_orphans_embedded.go`, `internal/platform/apps_orphans_darwin.go`, `internal/residuals/cask.go`, `rules/residual-macos.toml`

- **规则**：LaunchDaemon 只有在 `Label`、唯一 `AssociatedBundleIdentifiers`、`ProgramArguments` 和 `PrivilegedHelperTools/<component>.bundle` 都指向同一 owner 组件时才成为残留；清理先 `launchctl bootout system/<label>`，失败就停止，完成后 plist 与 helper 都必须不存在。用户级 `LaunchAgents` 孤儿扫描必须解析 plist 证明可执行文件已不存在（对无法解析、相对路径、空桩或未挂载外接卷 fail-closed），清理前 `OrphanOwnersAllGone` 同步复核；已安装 `.app` 使用异名反 DNS 数据目录时，由 `SupplementEmbeddedBundleOwners` 在扫描与复核阶段以真实已安装 bundle 内的字面量证据归属（排除废纸篓、缓存备份与挂载 DMG）。JDK/CLI 的可执行签名身份进入已安装集合，工具/运行时命名空间按 `tool_namespace_prefixes` 声明排除（孤儿扫描与 daemon 扫描共用同一判定，覆盖所有 `orphan_root`）；cask 的 variations 只有不改变 artifacts/uninstall/zap 时才可继续 brew 卸载。
- **禁止回退**：不能只凭 daemon 名称或厂商前缀认领服务，不能把服务拆成 plist/helper 两个普通项后单独删，不能跳过 bootout 或把 bootout 失败当成成功；不能退回仅靠 `~/Library/LaunchAgents` 文件名判孤儿，也不能只靠产品词模糊匹配而不核对 bundle 内完整标识字面量就压掉候选；不能把 cask 的任意 variations 直接放行，也不能恢复“有 variations 就一律拒绝”导致回退废纸篓；不能只按 `.app` 清单判断 JDK/CLI 是否仍在使用。不能把 `shared_vendor_prefixes` 当排除表（`com.google`、`com.jetbrains` 名下也是真实产品），也不能把工具命名空间改回逐条路径排除。
