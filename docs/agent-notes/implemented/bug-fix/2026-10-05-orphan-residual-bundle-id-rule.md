# Agent Note: Orphan residuals match exact Bundle IDs only

Status: implemented

## Problem

Orphan residuals are support files left by already-uninstalled applications. Looser criteria — vendor-family prefixes (com.google matches both Chrome and its keystone agents), name similarity, or "the probe could not tell" — claim files that still belong to live applications and their helpers, deleting working software's support files. The workspace pitfalls list records this as a user-stepped regression with a non-obvious root cause.

## Decision

`is_orphan_id` matches only the exact Bundle ID of an application whose owners are gone. Vendor-family criteria and "undetectable" fallbacks never widen the rule, in either direction. The scan gate is all-or-nothing: `orphan_owners_all_gone` requires every owner to be absent, and an unknown or reappeared owner refuses the whole orphan result instead of deleting the confirmable subset.

2026-10-16 audit: Spotlight misses nested apps and developer browsers. Before scan classification
and again before cleanup, supplement the live owner set using NSWorkspace and a bounded
LaunchServices registration dump, then verify the actual registered path's Info.plist.
Stale missing paths are not installation evidence; unreadable or mismatched present identities
refuse the batch. Queries include owner ancestors, preserving the existing family protections.
Only the canonical current-user Trash root counts as a removed location; symlinks resolving
outside it protect a live owner. No arbitrary directory named .Trash grants removal evidence.

A real trashed application's exact CFBundleIdentifier can make its matching residual Certain,
subject to the live-owner exclusion first. It cannot upgrade sibling products or SDK namespaces.
Directory-name shape alone remains Possible: no catalog lookup or disappearance assumption
proves those owners. Generic/country-code namespaces and the existing two-part mixed-case
rule conservatively reject ordinary rotated logs and compiler caches. Unsupported namespaces
may be omitted; this is a deliberate false-negative tradeoff, never deletion authorization.

All orphan candidates require explicit selection independently of confidence. The bilingual
modal calls the list candidates and explains evidence instead of asserting every item belongs
to an uninstalled app. Exact containers, signed App Groups and embedded helper identities
are Certain in per-app scans; containers/scripts and retained Qingjian data require manual
selection. Name/family matches and package receipts without an exact package identity stay
Possible. Exact system-extension identities are Certain but still require manual action.

2026-10-23 Go migration: `internal/app/residuals.go` keeps the core
`RequiresConfirmation` policy distinct from a presentation row's `Manual`
system-action restriction. User-data rows start unchecked but accept explicit
selection; Recommended reuses `DefaultSelection`, never confidence alone.
System extensions remain a separate settings-guidance action. Selection is not
deletion authority: the confirmed batch still passes the existing native
owner/identity/safety gates.

## Alternatives considered

Family-prefix matching over-claims shared vendor prefixes (`com.docker.docker` vs `com.docker.vmnetd`, `com.google.keystone.agent`). Per-item deletion when some owners are unknown — an unknown owner is not an absent one.

Promoting every syntactically valid ID after a Spotlight miss confuses absence of an index
entry with proof of an app identity. Using Possible to suppress selection misstates ownership.
Both are rejected. LaunchServices historical paths alone never upgrade confidence: the package
must still physically exist and its exact identity must be readable. Live owners take priority
even when a trashed copy exists.

## Consequences

Orphan scanning is conservative: one live or unknown owner suppresses the result. The bound tests pin real lookalike IDs (helpers, GPU agents, satellite bundles) as protected and exact orphan IDs as matched.

## Verification

- `src/platform/macos/residuals.rs::orphan_id_rule_keeps_live_owners_and_their_families`
- `src/platform/macos/residuals.rs::orphan_scan_finds_removed_apps_and_skips_live_ones`
- `src/platform/macos/residuals.rs::orphan_gate_refuses_when_any_owner_is_back_or_unknown`

Proved: organic red — the motivating over-claims were observed on the real machine per the workspace pitfalls list (recorded before this note existed); the bound tests reproduce the family-prefix lookalikes, the live-owner scan, and the unknown-owner gate refusal.

Additional regression bindings (2026-10-16):

- `src/platform/macos/residuals.rs::orphan_names_reject_rotated_logs_and_compiler_caches`
- `src/platform/macos/residuals.rs::orphan_evidence_upgrades_exact_removed_owner_without_preselection`
- `src/platform/macos/orphan_evidence.rs::registered_live_bundle_blocks_orphans_and_unknown_refuses`
- `src/platform/macos/orphan_evidence.rs::registration_records_keep_exact_paths_and_reject_unknown_output`
- `src/platform/macos/residuals.rs::scan_finds_embedded_helpers_scripts_recent_items_and_receipts`
- `src/core/apps.rs::residual_confirmation_is_independent_of_confidence_and_survives_dedup`

Proved: natural red for rotated logs: warp.log.old.0 parsed as Some instead of None in
`docs/agent-notes-evidence/2026-10-16-orphan-names-red.log`; restored focused scan green in
`docs/agent-notes-evidence/2026-10-16-orphan-names-green.log`.
Manufactured red cases each remove one guard and restore/re-run the same focused test:
live identity insertion (`docs/agent-notes-evidence/2026-10-16-registered-owner-red.log` and
`docs/agent-notes-evidence/2026-10-16-registered-owner-green.log`), exact removed-owner confidence
(`docs/agent-notes-evidence/2026-10-16-orphan-confidence-red.log` and
`docs/agent-notes-evidence/2026-10-16-orphan-confidence-green.log`), manual-selection exclusion
(`docs/agent-notes-evidence/2026-10-16-manual-selection-red.log` and
`docs/agent-notes-evidence/2026-10-16-manual-selection-green.log`).

Read-only native audit of all 48 original items: 13 false positives suppressed, Ghostty WebKit
upgraded to Certain using its actual trashed bundle identity, 34 remain Possible without an
independent app identity. No real residuals deleted. The host-specific row table is local in
docs/temp/2026-10-16-residual-confidence-audit.md; production behavior does not depend on it.

Final macOS validation (2026-10-16): cargo fmt --check, cargo build, strict all-target clippy,
rules check (schema 11, 13 rules), strict notes and UI localization/component guards pass.
Full library suite: 816 passed, 0 failed, 12 ignored. Final native read-only re-scan confirms
35 candidates (1 Certain, 34 Possible); all remain manually selected. No Windows-native
execution is claimed; its struct literals retain the original selection behavior.
P19 constraint merge, P28/P37 per-object identity, P31/P60 unknown-owner refusal and
P46 bounded process execution were specifically rechecked; Qingjian P49/P50 data
preservation and the earlier P65 Homebrew changes remain intact.

Go migration regression binding (2026-10-23):

- `internal/app/integration_test.go::TestResidualUserDataRequiresOptInNotPermanentDisabling`

Proved: natural red — before fixing the Go controller's policy mapping, the
focused test failed with `explicit user-data selection was incorrectly disabled`;
see `docs/agent-notes-evidence/2026-10-23-go-residual-opt-in-red.log`. The identical
focused command passes after separating system action from opt-in selection;
see `docs/agent-notes-evidence/2026-10-23-go-residual-opt-in-green.log`.

2026-11-09 shared SDK parents attribute by child; ownership and authorization are
separate dimensions:

`scanOrphanResidualsIn` now consumes `locations.review_dirs`: an entry matching a
declared shared parent (the crashreporter.data, crashlytics.data and Bugsnag
rows, plus the other declared rows) never becomes a
candidate itself. Only when the parent is a real directory — `os.Lstat`, so
symlinks are not followed — are its direct children run through the same
`orphanBundleID` / `appleOwnedBundleID` / `orphanID` criteria, and matches are
attributed with the review_dirs row's Source. `locations.orphan_excluded_dirs`
declares shared caches with no app-specific ownership contract. SDWebImage's
`com.hackemist.SDImageCache` and wasilibs' `com.github.wasilibs` are excluded as
whole subtrees, even when an SDK namespace happens to look like a Bundle ID.
These are discovery exclusions, not deletion authorization or a second safety
blacklist. No ordinary-cache cleaning capability is added by this change. The tray alert splits Possible-confidence rows
("ownership unverified", Review) from confirmed rows that may hold user data or
containers, and marks authorization per item via `ResidualNeedsAuthorization` —
the same predicate `cleanMacResidualsWith` uses to divert to the elevated path —
instead of grouping every Confirm item under "privileged services".

The tray model also carries the observed uninstall source. Only the Trash
watcher sets InTrash, in both pending and completed rows; app-directory diffs
say Removed, while an orphan sweep says Needs review and reports candidate
counts. Neither a missing index entry nor a candidate's name proves a Trash
action. Partial cleanup retains the original observation with the existing row.

Alternatives rejected: ad hoc SDK-name checks in Go instead of rule declarations;
mtime/atime activity as an ownership signal — a shared cache is written by every live app embedding the SDK, so activity never
proves an owner; child-shape heuristics (treating a default/ or hash-file
layout as evidence) — treating "does not parse as a Bundle ID" as evidence is
exactly the direction P31 forbids. The rule declaration is the single
authority.

Additional regression bindings (2026-11-09):

- `internal/residuals/apps_orphans_test.go::TestOrphanScanAttributesSharedSDKParentsByChildOnly`
- `internal/ui/leftover_alert_test.go::TestLeftoverGroupsSeparateOwnershipFromAuthorization`
- `internal/app/tray_leftover_info_test.go::TestTrayLeftoverInfosSeparatesReviewFromAuthorization`
- `internal/ui/leftover_alert_test.go::TestLeftoverAlertReportsObservedStatusAndAuthorization`
- `internal/app/tray_leftover_info_test.go::TestTrayLeftoverInfosPreservesUninstallEvidence`
- `internal/app/trash_watch_darwin_test.go::TestUninstallReportPreservesTrashObservation`

Proved: natural red — before the scan consumed review_dirs the focused orphan
test failed with the shared parents themselves listed as candidates
(`paths=[..., "Caches/com.plausiblelabs.crashreporter.data", ...]` vs the
child-attributed expectation); see
`docs/agent-notes-evidence/2026-11-09-orphan-shared-sdk-red.log`, green rerun in
`docs/agent-notes-evidence/2026-11-09-orphan-shared-sdk-green.log`.

Earlier grouping/flag compile failures are not behavioral red evidence. They are
superseded by the following focused manufactured runs, each disabling only one
guard and restoring it before the identical focused green run:

- Review grouping branch: `docs/agent-notes-evidence/2026-11-09-leftover-review-group-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-review-group-green.log`.
- Review flag mapping: `docs/agent-notes-evidence/2026-11-09-leftover-review-flag-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-review-flag-green.log`.
- Authorization flag mapping: `docs/agent-notes-evidence/2026-11-09-leftover-authorization-flag-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-authorization-flag-green.log`.

Proved: natural red for the extended shared-cache fixture: the scan returned
Caches/com.github.wasilibs and an SDImageCache namespace named
`com.gone.Namespace`; neither has app ownership. Before propagating uninstall
observations, both the UI and tray mapping failed assertions because orphan
candidates displayed In Trash, and the pending Trash row lost its actual
observation. Each identical focused command passed after the fix. Red/green
pairs are stored as:

- `docs/agent-notes-evidence/2026-11-09-orphan-shared-cache-exclusion-red.log`
  and `docs/agent-notes-evidence/2026-11-09-orphan-shared-cache-exclusion-green.log`.
- `docs/agent-notes-evidence/2026-11-09-leftover-observation-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-observation-green.log`.
- `docs/agent-notes-evidence/2026-11-09-leftover-observation-mapping-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-observation-mapping-green.log`.
- `docs/agent-notes-evidence/2026-11-09-leftover-trash-observation-red.log`
  and `docs/agent-notes-evidence/2026-11-09-leftover-trash-observation-green.log`.

The bilingual render regression independently checks ordinary candidates without
an authorization badge/tip and an authorization-requiring item with both. No
real user files were cleaned. Unknown SDK namespaces can still produce Possible
candidates until explicitly classified; name shape alone is never Certain.


2026-11-09 全入口约束与权限修复：

共享 SDK 父目录及无归属契约的缓存排除也应用到按应用扫描，且在父子去重之前执行。
否则厂商前缀会重新认领整个共享目录，并吞掉已经正确匹配的应用专属子目录。
review_dirs 的精确应用子目录仍可人工选择，orphan_excluded_dirs 整棵排除。

2026-12-15 收紧：文件提权接口只能直删，所以授权标记和入队必须先经
residualUsesPrivilegedRemoval 确认原处置方式已是 Permanent。回收失败不升级为直删。
独立的明确授权服务移除不变。

其余权限判定沿用 residualNeedsElevation：中央模块允许的系统
残留路径，或普通安全路径因父目录不可写而需要提权。普通路径仍必须通过冻结身份、
占用和数据库守卫；不能因为提权而绕过 Dispose 原本施加的活库保护。原有
「所有非系统白名单路径一律拒绝提权」断言被纠正为允许已复核的普通安全目标，
受保护根、被替换目标、新鲜数据库的反向断言仍必须拒绝。

- `internal/residuals/apps_residual_scan_test.go::TestMacAppResidualScanExcludesSharedSDKParents`
- `internal/residuals/apps_residual_clean_test.go::TestMacPrivilegeCannotEscalateTrashToUnlink`
- `internal/residuals/apps_residual_clean_test.go::TestMacResidualElevationAcceptsPermissionOnlyTarget`
- `internal/residuals/apps_residual_clean_test.go::TestMacPermissionOnlyElevationKeepsIdentityAndDatabaseGuards`
- `internal/residuals/apps_residual_clean_test.go::TestMacResidualCleanupRejectsMixedSnapshotsAndAllowsPermissionOnlyElevation`

Proved: natural red — 按应用扫描认领了三个共享 SDK 父目录，普通权限不足目标已经
进入 elevated 回调却仍被 allowed=false 拒绝。断言失败及同 focused 绿跑分别见
`docs/agent-notes-evidence/2026-11-09-residual-review-red.log` 和
`docs/agent-notes-evidence/2026-11-09-residual-review-green.log`。


共享目录约束覆盖用户与系统 Library 两个扫描根。补齐系统根夹具后自然红跑：
系统级 SDK 父目录仍被厂商匹配认领；统一过滤后同 focused 转绿，见
`docs/agent-notes-evidence/2026-11-09-residual-system-shared-red.log` 和
`docs/agent-notes-evidence/2026-11-09-residual-system-shared-green.log`。

Proved: manufactured red — 仅撤提权回调中的普通数据库检查，fresh-db 夹具收到
unsafe elevated target authorized；恢复后同 focused 通过。受保护根与身份替换分支
也保留真实对象检查。证据为
`docs/agent-notes-evidence/2026-11-09-residual-elevated-database-red.log` 和
`docs/agent-notes-evidence/2026-11-09-residual-elevated-database-green.log`。
