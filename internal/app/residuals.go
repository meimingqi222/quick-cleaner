package app

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func (r *Root) showResiduals(result residuals.ResidualScanResult, app *residuals.InstalledApp) {
	r.dismissLeftoverAlert()
	r.residual, r.residualApp = result, app
	r.apps.ResidualsOpen = true
	r.apps.OrphanLeftovers = result.Scope == residuals.ResidualScopeOrphanLeftovers
	r.apps.ResidualAppName = result.AppName
	r.apps.Residuals = nil
	var total uint64
	selected := result.DefaultSelection()
	for i, item := range result.Items {
		_, picked := selected[i]
		total += item.Size()
		r.apps.Residuals = append(r.apps.Residuals, view.AppsPageResidual{ID: fmt.Sprint(i), Path: item.Kind.DisplayLabel(), Size: core.FmtSize(item.Size()), Confidence: item.Confidence, Source: item.Source, Kind: item.Kind.Type, Manual: item.Kind.Type == residuals.ResidualSystemExtension, Selected: picked})
	}
	r.apps.ResidualSize = core.FmtSize(total)
	r.residualSummary()
	// One write: each product-log write fsyncs, and this runs on the UI thread.
	log.Print(strings.Join(formatResidualScanLog(result, selected), "\n"))
	r.apps.Occupancy = result.Occupancy
	// 说人话：勾选不等于一定会删，删除前还会再核一次，任一项不通过就整批不删。
	r.apps.ResidualNotice = core.NewText(
		"勾选的项目在删除前会再确认一次：应用确实已卸载、文件没有被替换、当前没被占用；任一项不通过就整批不删。",
		"Before deleting, each selected item is checked again: the app is really gone, the file has not been replaced, and nothing is using it. If any check fails, nothing is deleted.",
	)
	if len(result.Items) > 0 && result.Items[0].IsRegisteredRemnant() {
		r.apps.Notice = core.Text{}
		r.apps.ResidualNotice = core.NewText("主程序已移除，Windows 仍保留卸载登记。请勾选要清理的项目。如有安装目录，请先清理目录或与登记项一起勾选。", "The program has been removed, but Windows still lists it. Select the items to clean. If a folder remains, remove it first or select it together with the registration.")
		r.dashboard.StatusText = r.apps.ResidualNotice.Get(r.settings.Language)
	} else if app != nil && app.Discovery != nil {
		r.apps.ResidualNotice = core.NewText(
			"这是来源安装扫描出的项目：只清理扫描时冻结、且归属与占用复核通过的所选项目。",
			"These came from a source-install scan: only selected targets frozen at scan time that pass the live ownership and occupancy checks are cleaned.",
		)
	}
}

const maxResidualLogItems = 200

func formatResidualScanLog(result residuals.ResidualScanResult, selected map[int]struct{}) []string {
	scope := "卸载残留"
	if result.Scope == residuals.ResidualScopeOrphanLeftovers {
		scope = "孤儿残留"
	}
	var total uint64
	for _, item := range result.Items {
		total += item.Size()
	}
	limit := min(len(result.Items), maxResidualLogItems)
	lines := make([]string, 0, limit+2)
	lines = append(lines, fmt.Sprintf("残留扫描：范围=%s 应用=「%s」 共=%d 项 默认勾选=%d 项 总大小=%s",
		scope, result.AppName, len(result.Items), len(selected), core.FmtSize(total)))
	for i := 0; i < limit; i++ {
		item := result.Items[i]
		pick := "未选"
		if _, ok := selected[i]; ok {
			pick = "默认选"
		}
		lines = append(lines, fmt.Sprintf("  [%d/%d] [%s][%s] 来源=%s 类型=%s 大小=%s 路径=%s",
			i+1, len(result.Items), item.Confidence.Label(), pick, item.Source.Label(), item.Kind.KindLabel(), core.FmtSize(item.Size()), item.Kind.DisplayLabel()))
	}
	if len(result.Items) > limit {
		lines = append(lines, fmt.Sprintf("  ... 其余 %d 项已省略", len(result.Items)-limit))
	}
	return lines
}

// closeResiduals drops the review and its explanation together. The explanation
// describes the panel, so keeping it painted an unrelated banner on the page body.
func (r *Root) closeResiduals() {
	log.Printf("残留复核：关闭面板")
	r.apps.ResidualsOpen = false
	r.apps.Residuals = nil
	r.apps.ResidualSize, r.apps.SelectedSize = "0 B", "0 B"
	r.apps.Occupancy = residuals.ResidualOccupancy{}
	r.apps.ResidualNotice = core.Text{}
}

func (r *Root) residualSummary() {
	var bytes uint64
	for i, row := range r.apps.Residuals {
		if row.Selected && i < len(r.residual.Items) {
			bytes += r.residual.Items[i].Size()
		}
	}
	r.apps.SelectedSize = core.FmtSize(bytes)
}

func (r *Root) selectResiduals(mode int) {
	if r.busy() {
		return
	}
	recommended := r.residual.DefaultSelection()
	for i := range r.apps.Residuals {
		row := &r.apps.Residuals[i]
		_, picked := recommended[i]
		row.Selected = !row.Manual && (mode == 2 || mode == 1 && picked)
	}
	r.residualSummary()
}

func (r *Root) scanOrphanResiduals() {
	if r.busy() {
		return
	}
	r.apps.ResidualScanning = true
	r.start(false, nil, func(ctx context.Context) func() {
		result, err := r.orphanScan(ctx)
		return func() {
			r.apps.ResidualScanning = false
			if err != nil {
				r.apps.Notice = core.SameText(err.Error())
				r.failure(err)
				return
			}
			if result == nil {
				r.failure(fmt.Errorf("orphan inventory returned no evidence"))
				return
			}
			r.showResiduals(*result, nil)
		}
	})
}

func (r *Root) requestResidualClean() {
	if r.busy() {
		return
	}
	var items []residuals.ResidualItem
	var labels []string
	var totalBytes uint64
	picked := map[int]struct{}{}
	for i, row := range r.apps.Residuals {
		if row.Selected && !row.Manual && i < len(r.residual.Items) {
			item := r.residual.Items[i]
			picked[i] = struct{}{}
			items = append(items, item)
			labels = append(labels, item.DisplayLabelLang(r.settings.Language))
			totalBytes += item.Size()
		}
	}
	if len(items) == 0 {
		return
	}
	if items[0].IsRegisteredRemnant() && hasResidualSource(r.residual.Items, residuals.ResidualInstallDir) && !hasResidualSource(items, residuals.ResidualInstallDir) && hasResidualSource(items, residuals.ResidualUninstallEntry) {
		r.apps.ResidualNotice = core.NewText("请同时勾选安装目录。目录清理成功后，才会移除卸载登记。", "Select the installation folder too. The registration can be removed only after the folder is gone.")
		r.changed()
		return
	}
	app, scope := r.residualApp, r.residual.Scope
	// Rust closes the review dialog immediately when cleanup begins, keeping the
	// progress bar visible and unobscured in the main window. If authority fails
	// before any bytes are removed, the dialog and selection are restored.
	restoreResiduals := slices.Clone(r.apps.Residuals)
	restoreResidualSize := r.apps.ResidualSize
	restoreSelectedSize := r.apps.SelectedSize
	restoreOccupancy := r.apps.Occupancy
	restoreResidualNotice := r.apps.ResidualNotice
	restoreItems := slices.Clone(r.residual.Items)
	r.closeResiduals()

	r.apps.Cleaning = true
	p := cleaner.NewCleanProgress(uint64(len(items)), totalBytes)
	r.start(true, p, func(ctx context.Context) func() {
		allowed := false
		if scope == residuals.ResidualScopeOrphanLeftovers {
			allowed = orphanAbsent(ctx, items)
		} else if app != nil {
			allowed = r.residualAuthority(ctx, *app, items)
		}
		if !allowed || ctx.Err() != nil || p.Cancelled() {
			return func() {
				r.apps.Cleaning = false
				r.apps.Residuals = restoreResiduals
				r.apps.ResidualSize = restoreResidualSize
				r.apps.SelectedSize = restoreSelectedSize
				r.apps.Occupancy = restoreOccupancy
				r.apps.ResidualNotice = restoreResidualNotice
				r.residual.Items = restoreItems
				r.apps.ResidualsOpen = true
				r.apps.Notice = core.NewText("无法确认应用已移除或残留归属已变化。请关闭此窗口，刷新应用列表后重新扫描。", "Removal could not be confirmed or ownership changed. Close this panel, refresh the app list and scan again.")
				r.apps.ResidualNotice = r.apps.Notice
				r.record("clean_residuals", labels, 0, uint(len(items)), 0, 0)
			}
		}
		var owners []string
		if app != nil {
			// Only the reviewed app identity is authorized, not every
			// descendant launchd label under its namespace.
			owners = append(owners, app.RegistrySubpath)
		}
		report := r.cleanResiduals(ctx, slices.Clone(items), p, owners...)
		// Verification is limited to reviewed candidates, never a fresh discovery.
		remaining, err := r.verifyResiduals(ctx, items)
		programsGone := app != nil && app.Discovery != nil && residuals.DiscoveredProgramFilesAbsent(*app.Discovery)
		return func() {
			r.apps.Cleaning = false
			r.finishCleanup("clean_residuals", labels, report, p)
			if p.Cancelled() {
				return
			}
			if err != nil {
				log.Printf("残留清理后复核: %v", err)
				r.apps.Notice = core.NewText("无法确认清理结果。请刷新应用列表后重新扫描。", "Could not verify cleanup. Refresh the app list and scan again.")
				return
			}
			// Rust keeps the review closed after a clean: what survived is usually what
			// cannot be deleted, so reopening turns one clean into one popup per click.
			// The counts are reported above and the scan entry can list leftovers again.
			r.residual.Items = remaining
			r.apps.Notice = core.Text{}
			if scope != residuals.ResidualScopeApp || app == nil {
				return
			}
			// "Remove" and force-uninstall reach completion only here. Discovered
			// apps prove it by their captured program paths, never by residual
			// source labels, which deduplication and rescans do not preserve.
			follow := residuals.FollowUpResidualClean(restoreItems, picked, func(item residuals.ResidualItem) bool {
				return slices.ContainsFunc(remaining, func(left residuals.ResidualItem) bool { return left.Kind == item.Kind })
			})
			if len(restoreItems) > 0 && restoreItems[0].IsRegisteredRemnant() {
				if len(follow.LeftoverForApp) == 0 && len(report.Failed) == 0 && len(report.SkippedItems) == 0 && len(report.Manual) == 0 {
					r.dropAppFromList(app.ID)
				} else {
					r.apps.Notice = core.NewText("仍有卸载残留。请重新扫描并勾选安装目录和卸载登记。若文件被资源管理器占用，请重启 Windows 后再试。", "Some leftovers remain. Scan again and select the folder and registration. If File Explorer is using a file, restart Windows and retry.")
				}
				return
			}
			gone := programsGone
			if app.Discovery == nil {
				gone = residuals.AppGoneAfterResidualClean(restoreItems, follow.LeftoverForApp)
			}
			if len(follow.RetryItems) == 0 && gone {
				r.dropAppFromList(app.ID)
			}
		}
	})
}

func hasResidualSource(items []residuals.ResidualItem, source residuals.ResidualSource) bool {
	return slices.ContainsFunc(items, func(item residuals.ResidualItem) bool { return item.Source == source })
}
