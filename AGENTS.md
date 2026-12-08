# AGENTS.md

QuickCleaner 是 Windows / macOS 磁盘清理工具，使用 Go + MyGo 编写。产品入口为 `cmd/quick-cleaner`；同级的 `cmd/ui-gallery` 只是非破坏性的 UI fixture，不是产品入口。业务代码在 `internal/`，分层是 `ui → core → platform`，不要倒过来依赖。

## 开发方向

- 只维护 Go 版本。原 Rust + GPUI 参照树（`src/`、`examples/`、Cargo 与 Rust CI）已于 2026-11-01 删除；需要查旧行为时从该日期之前的 git 历史里看，不要恢复或重新引入 Rust 代码。
- 保留既有界面和交互，不做无关的重新设计。原生平台验收仍在进行中，现状见 [`GO_MIGRATION.md`](GO_MIGRATION.md)。

构建运行、CLI 与平台验收状态见 [`GO_MIGRATION.md`](GO_MIGRATION.md)，CLI 用法见 [`docs/CLI.md`](docs/CLI.md)。

`docs/` 默认不进库，需要长期维护的文档要在 `.gitignore` 里逐个放行。临时调查、审查和 spike 结论放进 `docs/temp/`，只保留在本地。

## 命令

日常验证（按改动范围选择，提交前核对相关 CI 要求）：

```bash
gofmt -l cmd internal assets rules tools
go vet ./...
go test -race ./...
go build ./...
go run ./cmd/quick-cleaner --no-elevate
```

`.github/workflows/go.yml` 在 Windows、macOS 和 Linux 检查格式、vet、race 测试和构建，并检查 Windows 资源。运行产品程序不是 dry run，实际操作仍会修改文件。

扫描性能可直接用 `go run ./tools/indexbench -mode refresh -product-discovery -rounds 2` 测量（macOS），无需启动 GUI；默认使用临时缓存副本，覆盖完整发现规划，并分开报告前台返回与后台保存等待时间。缓存解析/单树发现微基准用 `go run ./tools/indexbench`。参数及 CPU profile 用法见 [`tools/indexbench/README.md`](tools/indexbench/README.md)。

Windows 的 Git Bash 里，PATH 上的 `python`/`python3` 若解析到 `WindowsApps` 执行别名（商店版 Python），启动后会永久挂起且 `kill -9` 无效；文中 `python` 命令请换成非 WindowsApps 的解释器（`command -v -a` 查看），pre-commit 会自动跳过这类别名，也可用 `QC_PYTHON` 指定。

仓库带 `.githooks/pre-commit`（暂存 Go 文件的 gofmt 检查、agent-notes 反查提醒、PITFALLS 路由提醒与指针校验），clone 后可执行 `git config core.hooksPath .githooks` 启用；提交时以实际 hook 输出为准。

## Commit 前必做：核对立项 pitfalls

[`docs/PITFALLS.md`](docs/PITFALLS.md) 是唯一的 pitfalls 台账，编号以它为准（P10–P13 已废弃空缺，P18、P30、P55、P58、P59、P61 已移到 [`docs/PITFALLS-archive.md`](docs/PITFALLS-archive.md)）。不要整份读进上下文，按改动路由：

1. 准备 commit **之前**，对本轮改过的文件跑 `python scripts/pitfalls-for-path.py --staged`（或列出文件路径；pre-commit 也会打印），把列出的每一条完整读完。
2. 列出的条目视为 **必须过**：不能拆掉防护、不能把测试改成永远绿、不能用「看起来更合理」的回退（例如把「是文件」检查改回「存在」检查）。条目的决策和测试在它 `Note:` 指向的 note 里。
3. 路由只按路径命中。改动间接触及解析命令行、拉起卸载器、残留名字匹配、路径保护时，再用 `rg` 按关键词搜一遍 PITFALLS。
4. 核对结果写进自己的检查，不要默认「这次无关」。

新增条目的门槛比 note 高：用户已经踩过、跨模块、根因不直观、**而且**以后很容易被「看起来更合理」的改法改回去，才补进 PITFALLS。普通 bug 修复只写回归测试与明确 commit message；达到下一节门槛的决策才写 note。能写成测试或 lint 的约束，优先写成测试。新条目要短：一句规则、`Note:` 指针、`Paths:`（守卫所在的源文件、目录或 glob，不列测试文件）、禁止回退的写法；症状与根因留在 note 里。

`scripts/check-pitfall-notes.py`（CI 已接线）校验每条的 `Note:` 指向现存的 implemented note、`Paths:` 每项都匹配仓库里的文件；note 归档或改名、守卫文件改名时，必须同批更新指针。守卫代码已不存在的条目（`Paths: none`）移到归档文件。较早的条目以 Rust 实现写成，其中的 `.rs` 路径和测试名是历史记录，约束本身同样适用于 `Paths:` 指向的 Go 代码。

## 回归记录（agent-notes）

测试是默认。只有后续实现者可能合理地做出相反选择，并且决策满足下列任一条件时，才写 note：原因不写出来会让代码显得冗余或武断；被拒绝方案涉及非局部取舍；决策跨文件或构成公共/持久契约；定义安全、所有权、恢复、并发或兼容性边界。一个机制只保留一颗 note，更新既有 owner，不按 incident 复制兄弟 note。

普通修复使用最小足够机制：代码和测试已经清楚时只要回归测试与明确 commit message；原因能在一行内说清时，把注释写在未来容易被误改的位置。`Proved:` 不是必写仪式，只在测试和 commit message 不足以解释红绿证据时补一句；确需保留证据时提交到 `docs/agent-notes-evidence/`。

写 note 前用 `--find` 查 owner：

```bash
python tools/regression-notes/scripts/verify-notes.py --notes-dir docs/agent-notes --find "<关键词>"
```

确需新建时显式指定项目 notes 目录：

```bash
python tools/regression-notes/scripts/new-note.py --notes-dir docs/agent-notes <slug>
```

只在修改安全、授权、恢复、持久化、兼容性、所有权、并发或跨模块契约前，对相关路径按需反查并阅读确实影响当前选择的 note；routine local edits 不做这个仪式：

```bash
python tools/regression-notes/scripts/verify-notes.py --notes-dir docs/agent-notes --for-path <路径>
```

pre-commit 用 `--suggest` / `--stale` 做基于暂存 diff 的非阻塞发现；CI 对提交内容运行硬校验。本地全量校验与 CI 一致：

```bash
RETIRED="--retired-prefix src/ --retired-prefix examples/ --retired-prefix scripts/test_ui_"
python -X utf8 tools/regression-notes/scripts/verify-notes.py --notes-dir docs/agent-notes --strict-anchors $RETIRED
python -X utf8 tools/regression-notes/scripts/verify-notes.py --notes-dir docs/agent-notes --dump-anchors > anchors.txt
python -X utf8 scripts/check-anchors-vs-tests.py anchors.txt $RETIRED
```

`--retired-prefix` 只用于已删除的 Rust 参照树及其 UI 检查脚本：旧 note 引用的这些测试保留为历史，不要求存在。新 note 只能绑定现存的 Go 测试，锚点必须是引用文件里真实的 `func` 声明。

## 改代码时

- 路径能不能删，只问中央安全模块 `internal/core/safety.go`。不要在 cleaner / MFT / residuals 里再抄一份黑名单。
- Windows 卸载走官方 `UninstallString`，成功判据是登记项或安装目录没了，不是进程退出码 0。
- 界面文案走 `internal/ui/` 下的 i18n 代码；不要在视图里写死中英串。
- 永远不显示用户无法处理的提示。状态横幅、徽章、警告必须附带用户能执行的动作（或指向动作的路径）；纯事实陈述、用户读了也无事可做的状态（如「部分索引」）不允许出现在界面上——要么给它动作，要么不显示。判断标准：用户看完之后问「所以呢？我该做什么？」，如果答案是什么都做不了，这个提示就是噪音。
- 注释只写非显然的约束，不要叙述实现步骤。

## 规则（`rules/*.toml`）

- 规则是声明，不是回调；单个应用专用的逻辑留在 provider 里，不为它新增通用选择种类。
- 把 provider 逻辑迁成规则时，先用**未改代码**生成迁移基线（`rules/fixtures/*-baseline.json`），迁移后逐行一致；基线不许为让测试通过而改，测试里不留写基线的开关。
- 类别的安全等级与分组在 `engine.toml` 的 `[categories.*]`，文案在 `internal/ui/junk_i18n.go`。
