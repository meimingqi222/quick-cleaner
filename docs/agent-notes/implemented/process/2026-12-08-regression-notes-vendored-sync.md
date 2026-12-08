# Agent Note: Vendored regression-notes verifier 锁定上游 0.9.0 基线，同步时重放本地扩展

Status: implemented

## Problem

`tools/regression-notes/verify-notes.py` 是 regression-notes skill 的 vendored fork（笔记目录 `docs/agent-notes`），不是上游副本。它落后于上游 0.9.0：没有 `--suggest`、`--stale`/`--bound-changes`、`--metrics`、`--max-bindings`、`--staged`，`CLASSES` 里没有 `spec-change`，`--for-path` 还是旧输出格式。它同时带着上游完全没有的本地扩展，最重要的是 `--retired-prefix`：`.github/workflows/agent-notes.yml` 的 `$RETIRED` 和 `scripts/check-anchors-vs-tests.py` 都依赖它，用来放行约百条仍引用 2026-11-01 已删除 Rust 参考树的 note。

两边都直接：整份拷上游会删掉 `--retired-prefix`，CI 当场变红；不拷就永远拿不到建议/过期报告和 `spec-change` 类别。

## Decision

基线锁定上游 skill 0.9.0（`~/.agents/skills/regression-notes/SKILL.md`），升级一律「逐 hunk 差异合并 + 重放本地扩展」，不许整份替换。

保留的本地扩展，同步时必须逐条重放：

1. `--retired-prefix`：`check_verification` 的目标检查和新增的 `check_bound_tokens` 都按前缀放行（既不 error 也不 warning）。
2. `## Alternatives considered` 仍是 implemented/archived note 的必需段落（上游 0.9.0 改成可选）。
3. `## Verification` 缺 `Proved:` 仍是 error（上游降级为 warning），对应 AGENTS.md 的红跑证据要求。
4. `--check-install` 仍打印 agent doc 指针（AGENTS.md / README / docs/GOAL.md 等），上游删掉了这一段。
5. 上游新增的「任意段落里的 `path::anchor` 都检查」保留，但 bug-fix `## Verification` 之外的绑定目标文件不存在只记 warning；文件存在、锚点不存在在 `--strict-anchors` 下仍是 error。vendored 的阻断契约一直只有 `## Verification`，而已提交 note 里有两处历史引用——`platform/windows/residuals.rs` 的 `clean_residuals` 绑定（该文件在历史里从未存在）和 glob 形式的 `internal/**/*_test.go` 绑定——恢复上游严格语义会让它们红而挡住合并；那两处该由 note 所有者改成普通引用，不由同步任务代改。

`--strict-anchors` / `--dump-anchors` 语义上游未变：dump 仍只输出未归档 note 的 `## Verification` 锚点，checker 仍按 `--retired-prefix` 跳过历史锚点，CI 行为兼容。`--for-path` 换成新格式（每命中一行 `[locks] 路径: 标题`，下一行是决策首句，末行 `N note(s) cite M queried path(s)`），`.githooks/pre-commit` 的反查提醒同步改成按条目行匹配，并加上 `--suggest --staged` / `--stale --staged` 两个非阻断步骤。

同步步骤：

1. `diff -u tools/regression-notes/verify-notes.py <skill>/scripts/verify-notes.py`，逐 hunk 判断是上游演进还是本地扩展。
2. 以新版上游为底，重放上面 5 条（搜索 `retired_prefix`、`Alternatives considered`、`PROVED_RE`、`agent doc pointer`、`check_bound_tokens` 即可定位）。
3. 跑 `python3 -X utf8 -m unittest discover -s tools/regression-notes/tests`，再跑 `--strict-anchors $RETIRED`、`--dump-anchors` + `scripts/check-anchors-vs-tests.py`、`--check-install`、`--suggest/--stale --base HEAD`，全部必须退出 0。
4. `--for-path` 输出若再变，先改 `.githooks/pre-commit` 的解析再提交，否则反查提醒会静默失效。

## Alternatives considered

- 整份拷上游：删掉 `--retired-prefix`，CI 立即红，`scripts/check-anchors-vs-tests.py` 的历史锚点也不再被跳过。
- 保持旧快照：拿不到 `--suggest`/`--stale` 的非阻断报告，也无法记录 `spec-change`。
- 为迁就上游严格语义去改那两处历史绑定：超出同步任务范围，且没有仓库决策授权改别人的 note；改成 warning 是可回退的最小让步，note 修好后可以恢复上游 error 形式。
- 不改 pre-commit 解析：新格式下旧的 `note(s) cite` 判断仍会打印汇总之外的杂行，条目识别失效。

## Consequences

- 升级路径是差异合并而不是替换；本地扩展的存在靠本 note 和测试，而不是记忆。
- 非阻断报告（CI 两步 + pre-commit 两步）不会因为一次提交没带 note 而拦人，`--retired-prefix` 继续把历史引用当历史。
- 已知代价：note 正文里指向已删除文件的 `path::anchor` 只是 warning，需要人工看；`--metrics` / `--max-bindings` 仍默认关闭，属于尚未启用的可选门禁。

## Verification

- `tools/regression-notes/tests/test_upstream_sync.py::test_spec_change_class_is_accepted`
- `tools/regression-notes/tests/test_upstream_sync.py::test_suggest_and_stale_run_and_exit_zero_on_clean_tree`
- `tools/regression-notes/tests/test_upstream_sync.py::test_retired_binding_outside_verification_stays_history`
- `tools/regression-notes/tests/test_upstream_sync.py::test_for_path_lists_title_and_decision_in_new_shape`

Proved: 制造型红跑——只把 `CLASSES` 里的 `spec-change` 移除（回到同步前状态），focused 测试报 `unknown class folder (allowed: bug-fix, feature, ...)`；恢复后同一 focused 测试 OK。证据见 `docs/agent-notes-evidence/2026-12-08-regression-notes-sync-spec-change-red.log` 和 `docs/agent-notes-evidence/2026-12-08-regression-notes-sync-spec-change-green.log`。
