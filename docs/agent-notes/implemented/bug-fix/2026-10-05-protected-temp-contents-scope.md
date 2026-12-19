# Agent Note: Protected temporary roots support an explicit contents scope

Status: implemented

## Problem

Windows Temp was offered by the legacy provider but its protected root was rejected by both the plan and clean_dir_contents. Migrating it to path rules also filtered it as a protected residual. The root-preserving contents operation was being treated as tree removal, losing an existing target instead of implementing its intended scope.

## Decision

core safety remains the only protection authority. is_protected and is_contents_protected share the same checks; only the explicit Windows Temp contents extent permits retaining the protected root. Whole-root removal, Windows/System32, drive roots, home skeletons, whitelist and managed-session protection remain denied. Path discovery, plan validation and the contents cleaner consume this scope predicate. Child deletions still use all existing safety, identity, live-database, occupancy and link guards.

The rule root context is captured once. user_temp uses the trusted foreground-user resolver; unknown cannot fall back to the process temp directory. drive:<uppercase-letter> selects a bounded native root, with relative child paths. A dot target is allowed only for user_temp + contents without variables. Whole home/system/drive roots and tree removal of the dot target remain invalid.

## Alternatives considered

Skipping all safety checks for contents would expose protected subtrees. A synthetic child-path probe would obscure the authoritative scope. Keeping fixed system paths in the provider would preserve duplicate maintenance. Falling back from an unknown user root could select an administrator's resources. These are rejected.

## Consequences

Eight Windows fixed paths and two macOS fixed paths now use ordinary path rules. The obsolete constructors and two unused provider policies are removed. The path baseline expands to 46 entries; the remaining dynamic baseline has 43 rows. Dynamic SID, content and DNS discovery remain capabilities, with their further layout/age migration tracked by GOAL. Windows scope assertions read only system path names; the execution fixture deletes only a dedicated test sentinel and verifies its root survives. No actual Windows Temp, Hermes or ecosystem resource is cleaned.

## Verification

- `src/core/safety.rs::contents_scope_preserves_self_banned_roots_and_keeps_subtree_protection`
- `src/core/safety.rs::contents_scope_still_protects_whitelist_and_managed_worktrees`
- `src/core/rules/mod.rs::system_rules_keep_temp_scope_and_unknown_user_root_never_falls_back`
- `src/core/rules/mod.rs::root_scope_validation_rejects_skeleton_and_drive_escape`
- `src/core/rules/mod.rs::explicit_path_policies_match_pre_migration_baseline`
- `src/core/rules/mod.rs::provider_policy_defaults_match_migration_baseline`

Proved: before changing the scope predicate, the new API forwarded the existing is_protected check and the unchanged Temp assertion failed with cargo exit 101: "Temp contents must remain a supported scope". Saved evidence: `docs/agent-notes-evidence/2026-10-05-contents-scope-red.log`. The batch green and gates are recorded in RULES_REFACTOR_STATUS; this does not claim full Goal or macOS acceptance.

## 2026-12-19 清理范围复核

Windows 系统目录以系统 API 为准。只允许清空 Temp、SystemTemp、Logs 和 SoftwareDistribution/Download，保留这些根及用户 Temp 根。Windows Installer 和 Prefetch 都在保护范围内，卸载残留因此不再删除系统 Prefetch 文件。更新缓存保留近七天的文件，每轮只查询一次 wuauserv。服务处于过渡状态、WUA 安装忙或查询失败时保留。BITS 和 DoSvc 运行不代表 Windows Update 正在更新。8.3 别名展开后重新检查保护范围，不能直接拒绝短名用户的整个临时目录。

- `internal/cleaner/contents_windows_test.go::TestShortPathChecksExpandedWhitelist`

标准用户 Temp 与 Windows Temp 使用 24 小时逐文件门槛，目录时间不能授权删除新文件。只有标准根的 contents 规则默认勾选，拆分后不继承推荐。SQLite 伴随文件与主库共享年龄门槛，先删伴随文件，失败时保留主库。Windows 上年龄取修改时间与创建时间中较新的一个：安装程序解压时常把文件 mtime 还原成打包时间，只看 mtime 会删掉刚解压、尚未打开的文件。

- `internal/cleaner/cleaner_test.go::TestTempAgeAppliesToLeavesAndSQLiteFamilies`
- `internal/cleaner/age_windows_test.go::TestTempAgeKeepsFreshFileWithRestoredOldMtime`

扫描按同一年龄规则计算这些根的大小（`cleaner.MeasureAgedContents`，索引没有创建时间，不能用索引总量），清理后的剩余量也按此计算；未到期的文件不算候选，不作为「已跳过」上报，否则选中量与释放量对不上，目标还会以用户无法处理的剩余项留在列表里。未提权时 `system` 根规则照常列出但不默认勾选，避免只能以「权限不足」收场。

- `internal/cleaner/contents_age_test.go::TestAgedMeasurementMatchesWhatCleaningFrees`
- `internal/core/cleaner_leaf_windows_test.go::TestUnelevatedWindowsTempIsOfferedButNotPreselected`
- `internal/cleaner/contents_windows_test.go::TestFailedCompanionPreservesMain`
- `internal/core/cleaner_leaf_windows_test.go::TestWindowsTempDefaultSelectionIsLimitedToStandardRoots`
- `internal/platform/probe_tree_windows_test.go::TestUpdateCacheServiceActivity`
