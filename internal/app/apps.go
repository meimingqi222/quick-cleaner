package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func (r *Root) scanApps() {
	if r.busy() {
		return
	}
	r.apps.Scanning = true
	r.appIconSlot.Cancel()
	r.appIconTried = map[string]bool{}
	r.appIcons = map[string]*ui.Bitmap{}
	if !r.apps.ResidualsOpen {
		r.message("正在智能检索已安装软件与空间占用…", "Discovering installed apps and their disk usage…")
	}
	indexes, owner := volumeIndexes(r), r.diskOwner
	r.start(false, nil, func(ctx context.Context) func() {
		ctx = withCachedSizes(ctx, owner, indexes)
		apps, err := residuals.ListInstalledAppsProgress(ctx, func(partial []residuals.InstalledApp) {
			if ctx.Err() != nil {
				return
			}
			snapshot := partial
			r.publish(func() {
				if r.closed || r.job == nil || ctx.Err() != nil {
					return
				}
				r.installed = snapshot
				r.appsLoaded = true
				r.dashboard.AppsScanned = true
				r.dashboard.AppCount = len(snapshot)
				r.rebuildApps()
				r.kickAppIcons(snapshot)
				if !r.apps.ResidualsOpen {
					r.message(fmt.Sprintf("已列出 %d 款软件，正在测算占用…", len(snapshot)), fmt.Sprintf("Listed %d apps, measuring disk usage…", len(snapshot)))
				}
			})
		})
		return func() {
			r.apps.Scanning = false
			if err != nil {
				r.failure(err)
				r.apps.Notice = core.SameText(err.Error())
				return
			}
			r.installed = apps
			r.appsLoaded = true
			r.dashboard.AppsScanned = true
			r.dashboard.AppCount = len(apps)
			r.rebuildApps()
			r.kickAppIcons(apps)
			if !r.apps.ResidualsOpen {
				r.message(fmt.Sprintf("已加载 %d 款软件，估算总占用 %s", len(apps), r.apps.TotalSize), fmt.Sprintf("Loaded %d apps, about %s in total", len(apps), r.apps.TotalSize))
				r.apps.Notice = core.Text{}
			}
		}
	})
}

func (r *Root) kickAppIcons(apps []residuals.InstalledApp) {
	if r.appIconTried == nil {
		r.appIconTried = map[string]bool{}
	}
	type iconJob struct{ id, path string }
	var jobs []iconJob
	for _, app := range apps {
		if r.appIconTried[app.ID] {
			continue
		}
		r.appIconTried[app.ID] = true
		path, ok := app.IconCacheKey()
		if !ok {
			continue
		}
		jobs = append(jobs, iconJob{app.ID, path})
	}
	if len(jobs) == 0 {
		return
	}
	ctx, gen := r.appIconSlot.Context(r.ctx)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				core.LogPanic("app-icons", rec, debug.Stack())
			}
		}()
		pending := map[string]*ui.Bitmap{}
		flush := func() {
			if len(pending) == 0 {
				return
			}
			got := pending
			pending = map[string]*ui.Bitmap{}
			r.publish(func() {
				if r.closed || !r.appIconSlot.IsCurrent(gen) {
					return
				}
				r.mergeAppIcons(got)
			})
		}
		for _, job := range jobs {
			if ctx.Err() != nil {
				break
			}
			data := platform.AppIconPNG(job.path)
			if len(data) == 0 {
				continue
			}
			bitmap, err := ui.DecodeBitmap(data)
			if err != nil || bitmap == nil {
				continue
			}
			pending[job.id] = bitmap
			if len(pending) >= 12 {
				flush()
			}
		}
		flush()
	}()
}

func (r *Root) mergeAppIcons(batch map[string]*ui.Bitmap) {
	if r.appIcons == nil {
		r.appIcons = map[string]*ui.Bitmap{}
	}
	for id, bitmap := range batch {
		r.appIcons[id] = bitmap
	}
	for i := range r.apps.Apps {
		if bitmap, ok := batch[r.apps.Apps[i].ID]; ok {
			r.apps.Apps[i].Icon = bitmap
		}
	}
}

func (r *Root) rebuildApps() {
	r.apps.Apps = nil
	var total, filtered uint64
	for _, a := range r.installed {
		row := view.AppsPageApp{ID: a.ID, Name: a.Name, Version: a.Version, Publisher: a.Publisher, Size: core.FmtSize(a.EstimatedSize), Discovered: a.Discovery != nil, StoreApp: a.IsAppxPackage(), CanUninstall: a.CanUninstall(), HasLocation: a.InstallLocation != nil, ManualUninstall: residuals.RequiresManualUninstall(a), UninstallDeletesData: residuals.UninstallDeletesUserData(a)}
		if a.Suite != nil {
			row.DeadRegistrations = len(residuals.DeadSuiteProducts(context.Background(), a.Suite.ID))
		}
		row.Icon = r.appIcons[a.ID]
		if a.LastUsedDate != nil {
			row.LastUsed = *a.LastUsedDate
		}
		if a.InstallDate != nil {
			row.InstalledDate = *a.InstallDate
		}
		r.apps.Apps = append(r.apps.Apps, row)
		total += a.EstimatedSize
	}
	r.apps.View = residuals.FilterAndSortApps(r.installed, r.apps.Preset, r.apps.Search, r.apps.Sort)
	r.apps.StaleCount = 0
	for _, a := range r.installed {
		if residuals.IsRarelyUsed(a, residuals.NowUnixSecs()) {
			r.apps.StaleCount++
		}
	}
	for _, i := range r.apps.View {
		filtered += r.installed[i].EstimatedSize
	}
	r.apps.TotalSize, r.apps.FilteredSize = core.FmtSize(total), core.FmtSize(filtered)
}

// dropAppFromList removes a row whose program is verified gone and invalidates
// the disk views that still count its files.
func (r *Root) dropAppFromList(id string) {
	r.installed = slices.DeleteFunc(r.installed, func(inst residuals.InstalledApp) bool { return inst.ID == id })
	r.dashboard.AppCount = len(r.installed)
	r.rebuildApps()
	r.tree = nil
	r.treeStale = false
	r.searchTrees = map[string]*diskindex.SizeTree{}
	r.searchTreeStale = map[string]bool{}
	r.disk.Loaded = false
	r.disk.Stale = false
	r.syncSearchStale()
}

func (r *Root) findApp(id string) (residuals.InstalledApp, bool) {
	for _, a := range r.installed {
		if a.ID == id {
			return a, true
		}
	}
	return residuals.InstalledApp{}, false
}

func (r *Root) appsActions() view.AppsPageActions {
	return view.AppsPageActions{
		SetTab: func(t view.AppsPageTab) {
			r.apps.Tab = t
			if t == view.AppsPageDevEnvironments && !r.devLoaded {
				r.scanDev()
			}
		}, SetPreset: func(p residuals.AppFilterPreset) { r.apps.Preset = p; r.rebuildApps() }, SetSearch: func(s string) { r.apps.Search = s; r.rebuildApps() }, SortBy: func(c residuals.AppSortColumn) { r.apps.Sort.Toggle(c); r.rebuildApps() },
		RequestUninstall: r.requestUninstall, ScanResiduals: r.scanResiduals, StripDeadRegistrations: r.stripDeadRegistrations, OpenLocation: func(id string) {
			if a, ok := r.findApp(id); ok && a.InstallLocation != nil {
				r.open(*a.InstallLocation)
			}
		}, CopyInstallPath: func(id string) {
			if a, ok := r.findApp(id); ok && a.InstallLocation != nil {
				r.copy(*a.InstallLocation)
			}
		},
		RenderDevEnvironments: func(c *ui.Context) { r.dev.RenderContent(c, r.devActions()) },
		ScanOrphanLeftovers:   r.scanOrphanResiduals, CleanSelectedResiduals: r.requestResidualClean,
		OpenSystemExtensionSettings: func() { go func() { err := platform.OpenLoginItemsSettings(); r.publish(func() { r.failure(err) }) }() },
		CloseResiduals: func() {
			// The review is read-only until Clean is pressed; closing it must
			// not wait for an unrelated scan to finish.
			r.closeResiduals()
		},
		RestoreSuppressedLeftover: func(fp string) {
			if r.restoreOrphanBatch(fp) {
				r.refreshTrayLeftovers()
			}
		},
		SelectRecommended: func() { r.selectResiduals(1) }, SelectAllResiduals: func() { r.selectResiduals(2) }, ClearResidualSelection: func() { r.selectResiduals(0) },
		SetResidualSelected: func(id string, selected bool) {
			if r.busy() {
				return
			}
			for i := range r.apps.Residuals {
				if r.apps.Residuals[i].ID == id && !r.apps.Residuals[i].Manual {
					r.apps.Residuals[i].Selected = selected
				}
			}
			r.residualSummary()
		},
	}
}

func (r *Root) requestUninstall(id string) {
	a, ok := r.findApp(id)
	if !ok || !a.CanUninstall() || r.busy() {
		return
	}
	if residuals.RequiresManualUninstall(a) {
		guide := view.AppsPageApp{Name: a.Name, ManualUninstall: true}
		r.apps.Notice = core.NewText(guide.UninstallGuidance(view.Chinese), guide.UninstallGuidance(view.English))
		return
	}
	// A replaced bundle must not inherit the reviewed app's removal request.
	var identity *cleaner.TargetIdentity
	if a.InstallLocation != nil {
		if v, ok := cleaner.CaptureIdentity(*a.InstallLocation); ok {
			identity = &v
		}
	}
	sizeStr := ""
	if a.EstimatedSize > 0 {
		sizeStr = fmt.Sprintf(" (%s)", core.FmtSize(a.EstimatedSize))
	}
	title := core.NewText(fmt.Sprintf("确认卸载「%s」？", a.Name), fmt.Sprintf("Uninstall \"%s\"?", a.Name))
	var body core.Text
	if runtime.GOOS == "darwin" {
		if spec := residuals.ReviewedBinaryUninstaller(a.RegistrySubpath); spec != nil {
			if spec.Elevated {
				body = core.NewText(
					fmt.Sprintf("将调用经代码签名核验的官方卸载程序（需要管理员授权）移除「%s」%s，完成后由你确认清理残留。若官方卸载失败或取消，不会直接删除应用。", a.Name, sizeStr),
					fmt.Sprintf("Run the code-signature-verified official uninstaller (administrator authorization required) to remove \"%s\"%s, then review leftovers. If the official uninstaller fails or is cancelled, the app will not be deleted directly.", a.Name, sizeStr),
				)
			} else {
				body = core.NewText(
					fmt.Sprintf("将调用经代码签名核验的官方卸载程序移除「%s」%s，完成后由你确认清理残留。若官方卸载失败，不会直接删除应用。", a.Name, sizeStr),
					fmt.Sprintf("Run the code-signature-verified official uninstaller to remove \"%s\"%s, then review leftovers. If the official uninstaller fails, the app will not be deleted directly.", a.Name, sizeStr),
				)
			}
		} else {
			body = core.NewText(
				fmt.Sprintf("将通过已核验的 Homebrew 卸载、自带卸载程序或废纸篓移除「%s」%s，完成后由你确认清理残留。不会自动执行 Homebrew zap；无法核验卸载范围时会停止。", a.Name, sizeStr),
				fmt.Sprintf("Remove \"%s\"%s using verified Homebrew removal, its uninstaller or Trash, then review leftovers. Homebrew zap is never automatic; unverifiable removal scope stops the operation.", a.Name, sizeStr),
			)
		}
	} else if a.Suite != nil {
		count := len(a.Suite.RecoveryProducts())
		body = core.NewText(
			fmt.Sprintf("将通过 Windows Installer 缓存按 %d 个组件恢复卸载「%s」%s；不会用删除文件代替卸载，完成后扫描残留并由你确认清理。", count, a.Name, sizeStr),
			fmt.Sprintf("Recover-uninstall \"%s\"%s through Windows Installer cached packages across %d components; files are never deleted as a substitute for uninstall. Leftovers are scanned afterward for your review.", a.Name, sizeStr, count),
		)
	} else if a.IsAppxPackage() {
		body = core.NewText(
			fmt.Sprintf("将通过 Windows 应用包管理器官方卸载「%s」%s（同时清除该商店应用的本地沙盒数据），完成后扫描剩余关联残留并由你确认清理。", a.Name, sizeStr),
			fmt.Sprintf("This will uninstall \"%s\"%s via Windows Package Manager (also removing the Store app's local sandbox data), then scan any remaining leftovers for your review.", a.Name, sizeStr),
		)
	} else {
		body = core.NewText(
			fmt.Sprintf("将启动「%s」%s 官方卸载程序，完成后扫描卸载残留并由你确认清理。", a.Name, sizeStr),
			fmt.Sprintf("This will launch the official uninstaller for \"%s\"%s, then scan leftovers for your review.", a.Name, sizeStr),
		)
	}
	detail := core.NewText("卸载成功后会列出关联配置与缓存，仅清理你确认的项目。", "After a successful uninstall, only the leftover items you confirm will be cleaned.")
	if a.Suite != nil {
		detail = core.NewText("这是恢复式官方卸载：逐个使用 MSI 产品码卸载并在每步后核验；任一步失败会停止，不会改用删除文件兜底。", "This is recovery-style official uninstall: each exact MSI product code is uninstalled and verified; any failure stops the sequence and never falls back to deleting files.")
	}
	if a.Discovery != nil {
		detail = core.NewText("未注册 · 卸载并清理", "Unregistered · Uninstall and clean")
	}
	if residuals.UninstallDeletesUserData(a) {
		detail = core.NewText(
			detail.Get(core.Chinese)+"\n官方卸载操作会删除用户数据。请备份需要保留的内容，例如词库、学习记录和配置，包括存放在自定义目录的数据；残留选择无法阻止该删除。",
			detail.Get(core.English)+"\nThe official uninstall action deletes user data. Back up anything you need to retain, such as dictionaries, learning records and settings, including data in custom directories; leftover selection cannot prevent this deletion.",
		)
	}
	r.askConfirm(view.ConfirmUninstall, title, body, detail, func() {
		r.apps.Uninstalling = true
		r.apps.UninstallPhase = view.AppsPageDiscovering
		r.apps.UninstallAppName = a.Name
		r.markTrashSeen(a.ID)
		indexes := volumeIndexes(r)
		r.start(true, nil, func(ctx context.Context) func() {
			// Freeze discovery before official removal destroys ownership evidence.
			frozen, scanErr := r.scanAppResiduals(core.WithSizeIndexes(ctx, indexes), a)
			r.publish(func() {
				if r.apps.Uninstalling {
					r.apps.UninstallPhase = view.AppsPageRemoving
				}
			})
			var err error
			if ctx.Err() != nil {
				err = ctx.Err()
			} else if runtime.GOOS == "darwin" && a.InstallLocation != nil && (identity == nil || !identity.Recheck(*a.InstallLocation)) {
				err = fmt.Errorf("application installation identity unavailable or changed")
			} else {
				err = r.uninstallApp(a)
			}
			r.publish(func() {
				if r.apps.Uninstalling {
					r.apps.UninstallPhase = view.AppsPageVerifying
				}
			})
			var remaining []residuals.ResidualItem
			var still *residuals.StillRegisteredError
			partial := false
			if scanErr == nil && ctx.Err() == nil && (err == nil || errors.As(err, &still)) {
				remaining, scanErr = r.verifyResiduals(ctx, frozen.Items)
				if still != nil && scanErr == nil && ctx.Err() == nil {
					remaining, partial = residuals.ReviewRegisteredRemnants(ctx, a, remaining)
				}
			}
			cancelled := ctx.Err() != nil
			return func() {
				r.apps.Uninstalling = false
				if partial && !cancelled {
					r.record("uninstall", []string{a.Name}, 0, 1, 0, 0)
					frozen.Items = remaining
					r.showResiduals(frozen, &a)
					return
				}
				if err != nil {
					if a.Suite != nil {
						residuals.RecordDeadMSIProduct(a.Suite.ID, err)
					}
					log.Printf("卸载 %q: %v", a.Name, err)
					r.apps.Notice = uninstallFailureNotice(err)
					r.dashboard.StatusText = r.apps.Notice.Get(r.settings.Language)
					r.changed()
					r.record("uninstall", []string{a.Name}, 0, 0, 1, 0)
					return
				}
				r.record("uninstall", []string{a.Name}, 1, 0, 0, 0)
				r.apps.Notice = core.Text{}
				if scanErr != nil {
					log.Printf("卸载后残留复核: %v", scanErr)
					r.apps.Notice = core.NewText("卸载已完成。请刷新应用列表后重新扫描残留。", "Uninstall completed. Refresh the app list and scan for leftovers again.")
				}
				// Drop the row instead of rescanning: leftover shortcuts and
				// cache dirs let the inventory rediscover an uninstalled app,
				// so a fresh list can resurrect it. Rust drop_app_from_list
				// does the same and only invalidates the disk index.
				r.dropAppFromList(a.ID)
				if !cancelled && scanErr == nil {
					frozen.Items = remaining
					var total uint64
					for _, it := range remaining {
						total += it.Size()
					}
					if len(remaining) > 0 {
						r.message(
							fmt.Sprintf("「%s」卸载程序已完成，复核后仍有 %d 项残留（%s）", a.Name, len(remaining), core.FmtSize(total)),
							fmt.Sprintf("\"%s\" uninstaller finished — %d leftovers remain after verification (%s)", a.Name, len(remaining), core.FmtSize(total)),
						)
					} else {
						r.message(
							fmt.Sprintf("「%s」卸载程序已完成，未发现残留", a.Name),
							fmt.Sprintf("\"%s\" uninstaller finished — no leftovers found", a.Name),
						)
					}
					r.showResiduals(frozen, &a)
				}
			}
		})
	})
}

func (r *Root) scanResiduals(id string) {
	a, ok := r.findApp(id)
	if !ok || r.busy() {
		return
	}
	r.apps.ResidualScanning = true
	indexes := volumeIndexes(r)
	r.start(false, nil, func(ctx context.Context) func() {
		result, err := r.scanAppResiduals(core.WithSizeIndexes(ctx, indexes), a)
		if err == nil && ctx.Err() == nil {
			if reviewed, ok := residuals.ReviewRegisteredRemnants(ctx, a, result.Items); ok {
				result.Items = reviewed
			}
		}
		return func() {
			r.apps.ResidualScanning = false
			if err != nil {
				r.failure(err)
				r.apps.Notice = core.SameText(err.Error())
				return
			}
			r.showResiduals(result, &a)
		}
	})
}

func (r *Root) scanDev() {
	if r.busy() {
		return
	}
	r.dev.Scanning = true
	r.devMeasureSlot.Cancel() // a pending re-measure would overwrite the fresh scan
	r.message("正在扫描开发环境…", "Scanning developer environments…")
	r.start(false, nil, func(ctx context.Context) func() {
		result := core.DiscoverDevAssets()
		cancelled := ctx.Err()
		return func() {
			r.dev.Scanning = false
			if cancelled != nil {
				r.failure(cancelled)
				return
			}
			r.devLoaded = true
			r.dev.Assets = append(append(append(result.CondaEnvs, result.PythonEnvs...), result.NodePackages...), result.PythonTools...)
			r.dev.TotalLogical = result.Total.LogicalBytes
			r.dev.TotalReclaimable = result.RemovableExclusive
			live := map[string]bool{}
			for _, item := range r.dev.Assets {
				live[item.ID] = true
			}
			for id := range r.dev.Selected {
				if !live[id] {
					delete(r.dev.Selected, id)
				}
			}
			if !live[r.dev.ActiveID] {
				r.dev.ActiveID = ""
			}
			r.dev.Packages = map[string][]core.DevAssetItem{}
			r.message(fmt.Sprintf("已加载 %d 个开发环境资产，可释放 %s", len(r.dev.Assets), core.FmtSize(result.RemovableExclusive)), fmt.Sprintf("Loaded %d developer assets, %s reclaimable", len(r.dev.Assets), core.FmtSize(result.RemovableExclusive)))
		}
	})
}

func (r *Root) selectDev(id string) {
	r.dev.ActiveID = id
	for _, item := range r.dev.Assets {
		if item.ID != id {
			continue
		}
		if r.busy() {
			return
		}
		if _, ok := r.dev.Packages[id]; ok {
			return
		}
		if item.Kind.Type != core.DevVirtualEnv && (item.Kind.Type != core.DevPythonInterpreter || item.Kind.Scope != core.SiteUser || item.Kind.SitePackages == nil) {
			return
		}
		r.dev.LoadingSite = id
		r.start(false, nil, func(ctx context.Context) func() {
			var site, python string
			if item.Kind.Type == core.DevVirtualEnv {
				var siteOK, pythonOK bool
				site, siteOK = core.VenvSitePackages(item.Path)
				python, pythonOK = core.VenvPython(item.Path)
				if !siteOK || !pythonOK {
					return func() {
						r.dev.LoadingSite = ""
						r.message("环境包目录或解释器不可用。", "Environment package directory or interpreter unavailable.")
					}
				}
			} else {
				site, python = *item.Kind.SitePackages, item.Kind.Python
			}
			packages := core.PipPackages(site, python)
			paths := make([]string, len(packages))
			for i := range packages {
				paths[i] = packages[i].Path
			}
			occupancy := cleaner.SpotCheckInUse(paths)
			for i := range packages {
				packages[i].InUse = cleaner.SpotUnknown
				if state, known := occupancy[packages[i].Path]; known {
					packages[i].InUse = state
				}
			}
			cancelled := ctx.Err()
			return func() {
				r.dev.LoadingSite = ""
				if cancelled != nil {
					r.failure(cancelled)
					return
				}
				r.dev.Packages[id] = packages
				if r.dev.ActiveID != id {
					r.selectDev(r.dev.ActiveID)
				}
			}
		})
		return
	}
}

func (r *Root) devItems() []core.DevAssetItem {
	items := slices.Clone(r.dev.Assets)
	for _, ps := range r.dev.Packages {
		items = append(items, ps...)
	}
	return items
}
func (r *Root) devActions() view.DevEnvPageActions {
	return view.DevEnvPageActions{Rescan: r.scanDev, SetSearch: func(s string) { r.dev.Search = s }, SetFilter: func(f view.DevEnvFilter) { r.dev.Filter = f }, SelectAsset: r.selectDev,
		ToggleSelected: func(id string) {
			if r.busy() {
				return
			}
			for _, i := range r.devItems() {
				if i.ID == id && core.CanRemoveDevAsset(i) {
					r.dev.Selected[id] = !r.dev.Selected[id]
				}
			}
		},
		ClearSelection: func() {
			if !r.busy() {
				r.dev.Selected = map[string]bool{}
			}
		}, SelectAll: func() {
			if !r.busy() {
				for _, i := range r.dev.Assets {
					if core.CanRemoveDevAsset(i) {
						r.dev.Selected[i.ID] = true
					}
				}
			}
		}, InvertSelection: func() {
			if !r.busy() {
				for _, i := range r.dev.Assets {
					if core.CanRemoveDevAsset(i) {
						r.dev.Selected[i.ID] = !r.dev.Selected[i.ID]
					}
				}
			}
		},
		SelectSitePackages: func(id string) {
			if !r.busy() {
				for _, i := range r.dev.Packages[id] {
					if core.CanRemoveDevAsset(i) {
						r.dev.Selected[i.ID] = true
					}
				}
			}
		}, InvertSitePackages: func(id string) {
			if !r.busy() {
				for _, i := range r.dev.Packages[id] {
					if core.CanRemoveDevAsset(i) {
						r.dev.Selected[i.ID] = !r.dev.Selected[i.ID]
					}
				}
			}
		},
		RequestRemove: func(id string) { r.requestDevRemoval(map[string]bool{id: true}) }, RequestRemoveSelected: func() { r.requestDevRemoval(r.dev.Selected) },
	}
}

func devWhat(r *Root, item core.DevAssetItem) string {
	name := item.Kind.Name
	switch item.Kind.Type {
	case core.DevCondaEnv:
		return r.tr(fmt.Sprintf(" conda 环境「%s」", name), fmt.Sprintf(" the conda environment \"%s\"", name))
	case core.DevNodePackage:
		return r.tr(fmt.Sprintf(" %s 全局包「%s」", item.Kind.Manager, name), fmt.Sprintf(" the %s global package \"%s\"", item.Kind.Manager, name))
	case core.DevPythonTool:
		return r.tr(fmt.Sprintf(" CLI 工具「%s」", name), fmt.Sprintf(" the CLI tool \"%s\"", name))
	case core.DevPythonInterpreter:
		return r.tr(fmt.Sprintf(" Python 解释器「%s」的包目录", name), fmt.Sprintf(" the package directory of Python \"%s\"", name))
	case core.DevVirtualEnv:
		return r.tr(fmt.Sprintf("虚拟环境「%s」", name), fmt.Sprintf("the virtualenv \"%s\"", name))
	case core.DevPipPackage:
		return r.tr(fmt.Sprintf("pip 包「%s」", name), fmt.Sprintf("the pip package \"%s\"", name))
	default:
		return name
	}
}

func devRefusal(lang core.Language, reason core.RemovalRefusal) string {
	zh := map[core.RemovalRefusal]string{
		core.RemovalProtected:            "该路径受核心安全规则保护，不能移除",
		core.RemovalProtectedEnvironment: "base 环境与当前激活的环境不能移除",
		core.RemovalBusy:                 "该目标正被占用，或占用状态无法确认",
		core.RemovalUnsupportedTool:      "该生态的卸载命令尚未核实，只支持查看",
		core.RemovalUnverifiedSource:     "该条目来自按目录的降级扫描，未经生态确认，只支持查看",
		core.RemovalToolUnavailable:      "该生态的命令不可用（未安装或不在 PATH 上），无法安全移除",
		core.RemovalToolUnreadable:       "该生态的命令输出无法解析，暂不移除",
		core.RemovalNotRegistered:        "该目标已不在生态自己的清单里，或位置与扫描时不一致",
	}
	en := map[core.RemovalRefusal]string{
		core.RemovalProtected:            "This path is protected by the core safety rules",
		core.RemovalProtectedEnvironment: "The base environment and the active environment cannot be removed",
		core.RemovalBusy:                 "The target is in use, or its occupancy cannot be determined",
		core.RemovalUnsupportedTool:      "This ecosystem's uninstall command is not verified yet; view only",
		core.RemovalUnverifiedSource:     "This entry came from a directory fallback scan, not the ecosystem itself; view only",
		core.RemovalToolUnavailable:      "The ecosystem's command is unavailable (not installed or not on PATH)",
		core.RemovalToolUnreadable:       "The ecosystem's command output could not be parsed",
		core.RemovalNotRegistered:        "The target is no longer in the ecosystem's own inventory, or its location changed",
	}
	table := en
	if lang == core.Chinese {
		table = zh
	}
	if text, ok := table[reason]; ok {
		return text
	}
	return string(reason)
}

func (r *Root) dropRemovedDevAssets(items []core.DevAssetItem, outcomes []core.RemovalOutcome) {
	gone := map[string]bool{}
	for i, o := range outcomes {
		if o.Status == core.AssetRemoved && i < len(items) {
			gone[items[i].ID] = true
		}
	}
	if len(gone) == 0 {
		return
	}
	// No rescan follows, so the totals must follow the rows. The scan total
	// counts each unique file once; a removed item takes away its exclusive
	// bytes, while hard-linked files shared with other assets stay on disk.
	var removed uint64
	for _, item := range r.dev.Assets {
		if gone[item.ID] {
			removed += item.Size.ExclusiveReclaimableBytes
		}
	}
	r.dev.Assets = slices.DeleteFunc(r.dev.Assets, func(i core.DevAssetItem) bool { return gone[i.ID] })
	for id, packages := range r.dev.Packages {
		var shrink core.AssetStorageSize
		n := 0
		for _, p := range packages {
			if gone[p.ID] {
				shrink.LogicalBytes += p.Size.LogicalBytes
				shrink.ExclusiveReclaimableBytes += p.Size.ExclusiveReclaimableBytes
				shrink.FileCount += p.Size.FileCount
				n++
			}
		}
		r.dev.Packages[id] = slices.DeleteFunc(packages, func(i core.DevAssetItem) bool { return gone[i.ID] })
		if n == 0 {
			continue
		}
		// A package lives inside its environment, already counted in the total.
		for i := range r.dev.Assets {
			parent := &r.dev.Assets[i]
			if parent.ID != id {
				continue
			}
			removed += shrink.ExclusiveReclaimableBytes
			parent.Size.LogicalBytes = satSub(parent.Size.LogicalBytes, shrink.LogicalBytes)
			parent.Size.ExclusiveReclaimableBytes = satSub(parent.Size.ExclusiveReclaimableBytes, shrink.ExclusiveReclaimableBytes)
			parent.Size.FileCount = satSub(parent.Size.FileCount, shrink.FileCount)
			if parent.Kind.PackageCount != nil {
				count := max(*parent.Kind.PackageCount-n, 0)
				parent.Kind.PackageCount = &count // fresh pointer: the old one may be shared
			}
		}
	}
	r.dev.TotalLogical = satSub(r.dev.TotalLogical, removed)
	// Same formula as the scan: exclusive bytes of every removable asset.
	r.dev.TotalReclaimable = 0
	for _, item := range r.dev.Assets {
		if core.CanRemoveDevAsset(item) {
			r.dev.TotalReclaimable += item.Size.ExclusiveReclaimableBytes
		}
	}
	if gone[r.dev.ActiveID] {
		r.dev.ActiveID = ""
	}
	r.remeasureDev()
}

// remeasureDev re-reads the storage of the remaining assets in the background.
// The bookkeeping above is an estimate: a removed directory takes along
// hard-linked files no other measured asset shares, and files it shared with
// a remaining asset become that asset's exclusive bytes. Only a re-read knows.
// It is not a busy job, so the page stays usable; a newer scan or removal, or
// a changed asset list, discards the result.
func (r *Root) remeasureDev() {
	ids := make([]string, len(r.dev.Assets))
	dirs := make([]string, len(r.dev.Assets))
	for i, item := range r.dev.Assets {
		ids[i], dirs[i] = item.ID, item.Path
	}
	measure := r.measureDevStorage
	r.devMeasureSlot.Run(r, "dev-remeasure", func(context.Context) func() {
		total, sizes := measure(dirs)
		return func() {
			if len(sizes) != len(ids) || len(r.dev.Assets) != len(ids) {
				return
			}
			for i := range ids {
				if r.dev.Assets[i].ID != ids[i] {
					return
				}
			}
			for i := range r.dev.Assets {
				r.dev.Assets[i].Size = sizes[i]
			}
			r.dev.TotalLogical = total.LogicalBytes
			r.dev.TotalReclaimable = 0
			for _, item := range r.dev.Assets {
				if core.CanRemoveDevAsset(item) {
					r.dev.TotalReclaimable += item.Size.ExclusiveReclaimableBytes
				}
			}
		}
	}, nil)
}

func satSub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}

func (r *Root) requestDevRemoval(selected map[string]bool) {
	if r.busy() {
		return
	}
	var items []core.DevAssetItem
	var paths []string
	for _, i := range r.devItems() {
		if selected[i.ID] && core.CanRemoveDevAsset(i) {
			items = append(items, i)
			paths = append(paths, i.Path)
		}
	}
	if len(items) == 0 {
		return
	}
	name := items[0].DisplayName()
	title := r.tr(fmt.Sprintf("移除 %s？", name), fmt.Sprintf("Remove %s?", name))
	if len(items) > 1 {
		title = r.tr(fmt.Sprintf("批量移除选中的 %d 个项？", len(items)), fmt.Sprintf("Remove %d selected items?", len(items)))
	}
	what := devWhat(r, items[0])
	body := r.tr(
		fmt.Sprintf("将调用该生态自己的卸载命令移除%s。这不是清理缓存：移除后需要重新安装才能恢复，且不会回退成直接删除目录。", what),
		fmt.Sprintf("Runs the ecosystem's own uninstall command to remove %s. This is not cache cleanup: reinstalling is the only way back, and it never falls back to deleting files.", what),
	)
	if items[0].Kind.Type == core.DevVirtualEnv && len(items) == 1 {
		body = r.tr(
			fmt.Sprintf("将整目录删除%s。它已通过 pyvenv.cfg 验明是虚拟环境，且不在任何包管理器的登记里，目录本身就是全部状态。删除后可随时用 venv / poetry 重建，但里面的包需要重新安装。", what),
			fmt.Sprintf("Deletes %s together with its whole directory. It is verified as a virtualenv by pyvenv.cfg and registered in no package manager—the directory is its whole state. It can be recreated with venv / poetry, but its packages need reinstalling.", what),
		)
	}
	detail := targetDetails(paths)
	if len(items) > 1 {
		var bytes uint64
		var lines []string
		for i, item := range items {
			bytes += item.Size.ExclusiveReclaimableBytes
			if i < 6 {
				lines = append(lines, "· "+item.DisplayName())
			}
		}
		if len(items) > 6 {
			lines = append(lines, r.tr(fmt.Sprintf("...等共 %d 项", len(items)), fmt.Sprintf("...%d items in total", len(items))))
		}
		body = r.tr("将依次调用各生态的原生卸载命令移除选中的环境或包。这不是清理缓存：移除后需要重新安装，且不会直接删除文件。", "Runs the ecosystem's own uninstall command for each selected environment or package. This is not cache cleanup: reinstalling is required to restore, and it never falls back to direct deletion.")
		detail = r.tr(fmt.Sprintf("预计可释放：%s\n\n待移除清单：\n%s", core.FmtSize(bytes), strings.Join(lines, "\n")), fmt.Sprintf("Estimated reclaimable: %s\n\nTo be removed:\n%s", core.FmtSize(bytes), strings.Join(lines, "\n")))
	} else if len(items) == 1 && items[0].Kind.Type == core.DevPipPackage {
		version := "-"
		if items[0].Kind.Version != nil && *items[0].Kind.Version != "" {
			version = *items[0].Kind.Version
		}
		detail = r.tr(fmt.Sprintf("位置：%s\n版本：%s", items[0].Path, version), fmt.Sprintf("Location: %s\nVersion: %s", items[0].Path, version))
	} else if len(items) == 1 {
		detail = r.tr(fmt.Sprintf("位置：%s\n独占可释放：%s", items[0].Path, core.FmtSize(items[0].Size.ExclusiveReclaimableBytes)), fmt.Sprintf("Location: %s\nExclusive reclaimable: %s", items[0].Path, core.FmtSize(items[0].Size.ExclusiveReclaimableBytes)))
	}
	r.ask(title, body+"\n\n"+detail, func() {
		r.dev.Removing = true
		r.start(true, nil, func(ctx context.Context) func() {
			var outcomes []core.RemovalOutcome
			for _, i := range items {
				if ctx.Err() != nil {
					break
				}
				i.InUse = cleaner.SpotUnknown
				if state, known := cleaner.SpotCheckInUse([]string{i.Path})[i.Path]; known {
					i.InUse = state
				}
				outcomes = append(outcomes, core.RemoveDevAsset(i))
			}
			cancelled := ctx.Err() != nil
			return func() {
				r.dev.Removing = false
				r.dev.Selected = map[string]bool{}
				var ok, failed, skipped uint
				var notes []string
				for i, o := range outcomes {
					label := items[i].DisplayName()
					switch o.Status {
					case core.AssetRemoved:
						ok++
						notes = append(notes, r.tr(fmt.Sprintf("已移除 %s", label), fmt.Sprintf("Removed %s", label)))
					case core.AssetRefused:
						skipped++
						reason := devRefusal(r.settings.Language, o.Refusal)
						notes = append(notes, r.tr(fmt.Sprintf("未移除 %s：%s", label, reason), fmt.Sprintf("Did not remove %s: %s", label, reason)))
					default:
						failed++
						notes = append(notes, r.tr(fmt.Sprintf("移除 %s 未完成，状态未知，请手工确认：%s", label, o.Detail), fmt.Sprintf("Removing %s did not complete; state is unknown, verify manually: %s", label, o.Detail)))
					}
				}
				skipped += uint(len(items) - len(outcomes))
				r.record("remove_dev_assets", paths, ok, skipped, failed, 0)
				if len(items) == 1 && len(notes) == 1 {
					r.dashboard.StatusText = notes[0]
				} else {
					r.dashboard.StatusText = r.tr(
						fmt.Sprintf("批量移除完成：已移除 %d 项，失败 %d 项，跳过 %d 项", ok, failed, skipped),
						fmt.Sprintf("Batch remove finished: %d removed, %d failed, %d skipped", ok, failed, skipped),
					)
				}
				if !cancelled && failed > 0 {
					r.scanDev()
				} else if !cancelled {
					r.dropRemovedDevAssets(items, outcomes)
				}
			}
		})
	})
}

// stripDeadRegistrations is the explicit, evidence-gated last resort for suite
// products whose verified MSI uninstall already failed. Consent copy names
// every product and states exactly what happens: registration is removed,
// files are not touched by this action — they become ordinary residuals the
// existing scan owns. Consent cannot resurrect authority: every strip still
// revalidates evidence, profile claim and registration at execution time.
func (r *Root) stripDeadRegistrations(id string) {
	a, ok := r.findApp(id)
	if !ok || a.Suite == nil || r.busy() {
		return
	}
	dead := residuals.DeadSuiteProducts(context.Background(), a.Suite.ID)
	if len(dead) == 0 {
		return
	}
	names := make([]string, 0, len(dead))
	for _, product := range dead {
		names = append(names, product.ProductName)
	}
	zh := "以下组件的官方卸载已验证失败（错误证据已记录），继续等待它们无法自行修复：\n\n" + strings.Join(names, "\n") + "\n\n此操作只移除这些组件在 Windows Installer 中的卸载登记，不删除任何文件；登记清除后文件成为普通残留，由残留扫描流程处理。此操作不可撤销。"
	en := "The verified official uninstall already failed for these components (typed evidence recorded); they cannot repair themselves:\n\n" + strings.Join(names, "\n") + "\n\nThis only removes their Windows Installer registrations — no files are deleted by this action; payloads become ordinary residuals handled by the residual scan. This cannot be undone."
	r.askConfirm(view.ConfirmDelete, core.NewText("清除死亡组件的卸载登记", "Remove dead uninstall registrations"), core.Text{}, core.NewText(zh, en), func() {
		r.apps.Uninstalling = true
		r.start(false, nil, func(ctx context.Context) func() {
			failures := []string{}
			stripped := 0
			for _, product := range dead {
				if err := residuals.StripDeadMSIProduct(ctx, product.ProductCode, a.Suite.ID); err != nil {
					failures = append(failures, product.ProductName+": "+err.Error())
					continue
				}
				stripped++
				r.record("strip-registration", []string{product.ProductName}, 1, 0, 0, 0)
			}
			return func() {
				r.apps.Uninstalling = false
				if len(failures) > 0 {
					r.apps.Notice = core.NewText(
						fmt.Sprintf("部分登记清除失败：%s", strings.Join(failures, "；")),
						fmt.Sprintf("Some registrations could not be removed: %s", strings.Join(failures, "; ")),
					)
					return
				}
				r.apps.Notice = core.NewText(
					fmt.Sprintf("已清除 %d 项死亡组件的卸载登记；文件未动，可扫描残留完成清理。", stripped),
					fmt.Sprintf("Removed %d dead registrations; files untouched — use residual scan to finish cleanup.", stripped),
				)
				r.scanApps()
			}
		})
	})
}
