# Agent Note: Windows UI polish closes narrow-window, localization, and system-file affordance gaps

Status: implemented

## Problem

Windows acceptance exposed several independent UI defects: the window could be resized until fixed shell layouts collapsed; the process table wrapped Windows service account names inside fixed-height rows; Declutter used macOS download examples and showed zero scan results before scanning; switching language did not retranslate localized status text; Windows showed the macOS-only APFS snapshot category; the scroll thumb looked like a stray edge line; and Disk Lens offered ordinary delete controls for install- or servicing-owned files under `Program Files`, `Windows\Installer`, and `Windows\SoftwareDistribution`.

## Decision

- Set a practical minimum main-window size of 1000×700 DIPs; at that width the current shell, cards, and docked action bars remain usable.
- Keep process-table numeric/user fields single-line, widen the user column, and keep gaps between right-aligned columns for `NETWORK SERVICE`/`LOCAL SERVICE`.
- Use Windows-specific Downloads examples/copy and honest pending empty states when `DeclutterPage.Platform` is Windows, and show Pending rather than fabricated zero result counts before a scan.
- Keep localized status messages as zh/en pairs only while the visible text still belongs to that pair, so a later unlocalized error is not hidden.
- Filter macOS-only Local Snapshot categories out of Smart Clean off macOS, including totals and counts.
- Give scrollbars a visible track and slightly larger thumb hit area.
- Add `core.IsSystemManagedLocation` as a central classifier for install/servicing-owned Windows locations, and use it only to withhold Disk Lens arbitrary-selection/delete affordances and large-file visibility. It does not broaden cleanup authorization or alter owner-aware uninstall/package channels.

## Alternatives considered

- Fully responsive narrow layouts below 1000px: rejected for this pass because the desktop product uses dense fixed-width tables and docked controls; a minimum size plus dropping lower-priority Apps columns and narrowing the search input below 1100px is truthful and prevents broken interaction.
- Expanding `IsProtected` to cover all `Program Files` descendants: rejected because existing owner-aware removal rules intentionally distinguish install-managed locations. Disk Lens arbitrary deletion is narrower than the central protection bit.
- Hiding every zero-size category on all platforms: rejected because scan completeness is useful for categories meaningful on the current platform; only platform-inapplicable Local Snapshots are filtered.

## Consequences

Windows users cannot resize into the known-broken 800×600 layout. Copy and scan states no longer describe macOS artifacts as Windows facts. Existing status messages follow language switching, while direct unlocalized errors still display verbatim. High-risk installed-application and servicing files remain visible for disk accounting, but Disk Lens no longer presents them as ordinary arbitrary-delete candidates.

## Verification

- `internal/ui/dashboard_test.go::TestDashboardLocalizedStatusFollowsLanguageSwitch`
- `internal/ui/declutter_page_test.go::TestDeclutterWindowsCopyAndUnscannedCards`
- `internal/ui/junk_test.go::TestJunkPageHidesMacOnlyLocalSnapshotsOffMac`
- `internal/ui/status_page_test.go::TestStatusProcessUserColumnFitsWindowsServiceAccounts`
- `internal/cleaner/safety_test.go::TestWindowsSafetyPolicy`
- `internal/diskindex/disk_tree_test.go::TestLargestFilesHidesWindowsManagedSubtrees`
- `internal/ui/apps_page_test.go::TestAppsPageMinimumWidthKeepsNameColumnLegible`
- `internal/ui/apps_page_test.go::TestAppsColumnIndicesCompactAtMinimumWidth`
- `internal/ui/apps_page_test.go::TestAppsSearchInputStaysInsideMinimumWidth`
- `internal/ui/apps_page_test.go::TestAppsSearchWidthCompactsBelowElevenHundred`

Proved: manufactured red — disabling the status-pair guard left the English status visible after switching to Chinese; disabling the Smart Clean platform filter exposed `APFS Local Snapshots`; making `systemManagedLocation` return false failed the Windows policy expectations. Combined focused red output is in `docs/agent-notes-evidence/2026-11-28-windows-ui-polish-red.log`. Restoring the guards passes the focused UI and core tests in `docs/agent-notes-evidence/2026-11-28-windows-ui-polish-green.log`.
