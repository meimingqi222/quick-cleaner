# Pitfalls 归档

守卫代码已不在仓库里的 pitfalls（Rust 构建、GPUI，或职责已移交 MyGo 组件）。编号保留、不复用；只作历史参考，不参与提交前路由。若 Go 代码重新出现同类逻辑，把条目移回 [`PITFALLS.md`](PITFALLS.md) 并补上 `Paths:`。

---

## P18 规则远程缓存水位（已退休）

Note: `2026-10-05-bundled-runtime-rules.md`
Paths: none

用户取消远程规则下发；客户端不再加载规则下载缓存，旧水位算法及回归仅留历史归档。不能恢复下载入口或将静态清单迁移误称为通用规则重构全部完成。

---

## P30 GPUI 死锁补丁与 `runtime_shaders` 不能删

Note: `2026-10-15-shared-gpui-kit.md`
Paths: none

补丁现由兄弟仓库 `../gpui-app-kit/vendor/gpui` 单点维护，两个应用的根 Cargo manifest 必须 patch 到同一来源。
不能只在依赖库 manifest 中声明 patch，也不能退回没有激活死锁修复的 registry 版本。`runtime_shaders` 免 Metal Toolchain，仍须保留。

---

## P55 本机工具链落后于 CI 的 stable 时，clippy / fmt 会「本地绿、CI 红」

Note: `2026-10-28-ci-stable-toolchain.md`
Paths: none

- **症状**：`cargo clippy --all-targets -- -D warnings` 与 `cargo fmt --check` 在本机全绿，推送后 CI 立刻挂在 Clippy / Check formatting。
- **根因**：CI 用 `dtolnay/rust-toolchain@stable`，随上游前进；本机 rustup 可能停在旧版本。新 clippy 会新增 lint（0.0.10 这轮是 1.99 的 `question_mark`），旧 rustfmt 的换行决策也可能不同。
- **防护**：提交前确认 CI 当前 stable 版本，用相同版本的 rustfmt 与 clippy 复核；CI 报错里的行号与 lint 名提供具体诊断。
- **禁止回退**：不能因为「本地过了」就断定 CI 会过；不能用 `#[allow]` 消掉新 lint，要按 lint 建议改写（这轮把比较符前缀拆成 `split_cmp_op`，行为不变）。

---

## P58 本地化守卫不能按某一种写法匹配，基线为 0 不代表没有内联文案

Note: `2026-10-12-ui-inline-cjk-guard.md`
Paths: none

- **症状**：守卫一直报 `remaining baseline: 0`，英文界面却在开发环境批量移除、相似照片、磁盘面包屑、残留弹窗等处显示中文。
- **根因**：旧守卫只匹配 `Language::Zh => "`。`if lang == Language::Zh`、元组 `match`、`(View, Language::Zh) =>`、带花括号的 `bilingual` 分支，以及完全没有英文分支的硬编码全部漏网，一共 89 处。
- **防护**：
  - [`check-ui-localization.py`](../scripts/check-ui-localization.py) 统计 i18n 之外 UI 代码里含中文或全角标点的字符串字面量；注释、测试模块、日志 / 断言宏和 `.expect` 的参数不算。
  - 测试：`scripts/test_ui_localization.py`（每种已知写法各一例）、`english_copy_has_no_cjk_and_keeps_every_count`。
- **改 UI 文案或这个守卫时**：
  - 不要把「剔除诊断调用」扩到状态栏、弹窗用的 `bilingual` / `Text::new`，它们是界面文案。
  - 不要为了让守卫变绿往基线里记例外；基线必须保持为空。
  - `core` / `platform` 的错误 payload 保持语言中立，中文外壳放在 `tr_scan_error` 一类的 `tr_*` 里。

---

## P59 搜索框的退格 / 删除只能由 `search_box` 组件实现，不能交回调用方

Note: `2026-10-12-search-box-backspace.md`
Paths: none

- **症状**：开发环境搜索框按 Backspace 删不掉文字（光标在末尾时无反应，在中间时删掉右边的字）。
- **根因**：`search_box` 曾让每个调用方传 `on_backspace`，四个搜索框四种写法；开发环境页把退格接到了实现 Delete 键的 `text_input_delete`（它的布尔参数选的是哪个输入框，不是删除方向）。
- **防护**：
  - [`search_box`](../src/ui/components/search_input.rs) 不再接受退格回调，Backspace / Delete 在组件内统一走 `delete_backward` / `delete_forward` → `binding.changed`。
  - 测试：`backspace_removes_before_caret_and_delete_after`（末尾、中间、多字节字符）。
- **改搜索框或新增输入框时**：
  - 不要重新加 `on_backspace` / `on_delete` 之类的编辑回调；页面差异放进 binding 的 `on_change`。
  - 接编辑回调时按函数实现判断删除方向，不要按函数名或布尔参数猜。

---

## P61 搜索选区不能排序后丢掉锚点与光标方向

Note: `2026-10-14-directed-search-selection.md`
Paths: none

- **症状**：Shift 反向方向键扩大选区，不能缩回；反向鼠标选区后键盘行为不正确。
- **根因**：仅保留排序范围，失去固定锚点与活动光标的区别。
- **防护与测试**：sel 保存 anchor..caret；绘制/切片单独规范化，原生 UTF-16 接口保留 reversed；真实键鼠事件及组合输入测试见 Note。
- **禁止回退**：不能对状态 sel 排序；不能用有向 sel 直接切片；不能只改键盘而漏掉鼠标和输入法方向。
