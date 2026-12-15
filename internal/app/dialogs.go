package app

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func (r *Root) renderDialogs(c *ui.Context) {
	// Destructive confirmations suspend update/FDA prompts, never vice versa.
	if r.confirming {
		r.confirmation.Language = r.settings.Language
		r.confirmation.Render(c, view.ConfirmationDialogActions{
			Accept:        func(id string) { r.resolveConfirmation(id, true) },
			Cancel:        func(id string) { r.resolveConfirmation(id, false) },
			SkipAndClean:  r.skipConfirmation,
			ToggleApp:     r.toggleConfirmApp,
			ToggleAllApps: r.toggleAllConfirmApps,
		})
		return
	}
	if r.permission.Open {
		r.permission.Language = r.settings.Language
		r.permission.Render(c, view.PermissionDialogActions{Later: r.dismissPermission, CheckStatus: r.checkPermission, OpenSettings: r.openFDASettings, SetDontAsk: func(on bool) { r.permission.DontAsk = on; r.settings.MacOSFDADismissed = on; r.save(r.settings) }})
		return
	}
	if r.updates != nil && r.update.ShowDialog {
		view.UpdateDialog{Open: true, Language: r.settings.Language, Update: r.update}.Render(c, view.UpdateDialogActions{Later: r.updates.DismissDialog, SkipVersion: r.updates.SkipVersion, Download: r.updates.StartDownload, Retry: r.updates.Retry, Install: r.requestInstallUpdate, OpenRelease: func(url string) {
			go func() { err := mygo.Shell.OpenExternal(url); r.publish(func() { r.failure(err) }) }()
		}})
	}
}

func (r *Root) openFDASettings() {
	go func() {
		err := platform.OpenFullDiskAccessSettings()
		r.publish(func() { r.failure(err) })
	}()
	bundle, ok := platform.EnclosingAppBundle()
	if !ok {
		return
	}
	ctx, gen := r.fdaSlot.Begin(r.ctx)
	r.permission.Busy = false
	go func() {
		text := platform.FDADropText{}
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for tick := 0; tick < 2000; tick++ {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			r.publish(func() {
				if !r.fdaSlot.IsCurrent(gen) {
					return
				}
				if !r.permission.Open {
					r.fdaSlot.Cancel()
					platform.HideFDADrop()
					return
				}
				if tick%4 == 0 && r.hasFullDiskAccess() {
					r.grantFullDiskAccess()
					return
				}
				if !platform.FDADropVisible() || tick < 80 {
					zh := r.settings.Language != core.English
					text = platform.FDADropText{AppName: "QuickCleaner"}
					if zh {
						text.Line1, text.Line2 = "拖拽到上方窗口列表中松手", "无需翻找文件，松手即完成授权"
					} else {
						text.Line1, text.Line2 = "Drag into the list above to authorize", "Release to grant access instantly"
					}
					// AppKit only from the main-thread publisher, matching Rust's update callback.
					platform.ShowFDADrop(bundle, text, tick >= 20)
				}
			})
		}
		r.publish(func() {
			if r.fdaSlot.IsCurrent(gen) {
				platform.HideFDADrop()
			}
		})
	}()
}

func (r *Root) checkPermission() {
	if r.permission.Busy {
		return
	}
	r.permission.Busy = true
	gen := r.fdaSlot.Current()
	probe := r.hasFullDiskAccess
	go func() {
		var access bool
		var panicked any
		var stack []byte
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					panicked = rec
					stack = debug.Stack()
				}
			}()
			access = probe()
		}()
		if panicked != nil {
			core.LogPanic("fda-check", panicked, stack)
		}
		r.publish(func() {
			if !r.fdaSlot.IsCurrent(gen) {
				return
			}
			r.permission.Busy = false
			if panicked != nil {
				r.failure(fmt.Errorf("internal error: %v", panicked))
				return
			}
			if access {
				r.grantFullDiskAccess()
			} else {
				r.dashboard.FullDiskAccess = false
				r.permission.Status = core.NewText("尚未确认权限。设置后请再次检查。", "Access is not confirmed. Check again after changing settings.")
			}
		})
	}()
}

// mygoUpdates installs the signed releases that `mygo build` publishes on
// GitHub (mygo.json updates).
type mygoUpdates struct{}

func (mygoUpdates) Enabled() bool { return mygo.Updater.Enabled() }
func (mygoUpdates) Check(ctx context.Context) (*view.AvailableUpdate, error) {
	up, err := mygo.Updater.Check(ctx)
	if err != nil || up == nil {
		return nil, err
	}
	return &view.AvailableUpdate{Version: up.Version, Notes: up.Notes, ReleaseURL: releasePage + "v" + up.Version, Install: up.Install}, nil
}

const releasePage = "https://github.com/meimingqi222/quick-cleaner/releases/tag/"

func (r *Root) startUpdates() {
	r.updates = view.NewUpdateController(Version, view.UpdatePreferences{AutoCheck: r.settings.AutoCheckUpdates, SkippedVersion: r.settings.SkippedUpdateVersion, LastCheckAt: r.settings.LastUpdateCheckAt}, nil, mygoUpdates{})
	u := r.updates
	ctx := r.ctx
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-u.Changes():
				r.publish(func() {
					snapshot := u.Snapshot()
					previousError := r.update.ManualCheckError
					r.update = snapshot
					r.refreshUpdateChrome()
					// The controller mutex must never be held across a synchronous
					// main-thread dispatch or a settings save.
					r.applyUpdatePreferences(snapshot.Preferences)
					if snapshot.ManualCheckError != "" {
						r.dashboard.StatusText = snapshot.ManualCheckError
					} else if previousError != "" && r.dashboard.StatusText == previousError {
						r.dashboard.StatusText = ""
					}
					if snapshot.Status.Kind == core.UpdateNotAvailable {
						r.message("当前已是最新版本。", "You are up to date.")
					}
					if snapshot.ReadyToQuit {
						// The update is on disk; the relaunched process runs it.
						r.Close()
						mygo.App.Relaunch()
					}
				})
			}
		}
	}()
	u.StartScheduler()
}

func (r *Root) applyUpdatePreferences(p view.UpdatePreferences) {
	if r.settings.AutoCheckUpdates == p.AutoCheck && sameOptionalValue(r.settings.SkippedUpdateVersion, p.SkippedVersion) && sameOptionalValue(r.settings.LastUpdateCheckAt, p.LastCheckAt) {
		return
	}
	r.settings.AutoCheckUpdates = p.AutoCheck
	r.settings.SkippedUpdateVersion = p.SkippedVersion
	r.settings.LastUpdateCheckAt = p.LastCheckAt
	r.save(r.settings)
	r.installMenu()
}

func sameOptionalValue[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func (r *Root) grantFullDiskAccess() {
	if !r.dashboard.FullDiskAccess {
		r.fdaRescanPending = true
	}
	r.nextPermissionGeneration()
	platform.HideFDADrop()
	r.permission.Status = core.NewText("已确认完全磁盘访问权限。", "Full Disk Access confirmed.")
	r.permission.Open = false
	r.dashboard.FullDiskAccess = true
	r.message("已确认完全磁盘访问权限。", "Full Disk Access confirmed.")
	r.startDiskWatch()
	r.resumeFDAScan()
}

func (r *Root) startDiskWatch() {
	if r.closed || !r.dashboard.MacOS || !r.dashboard.FullDiskAccess || r.permission.Open || r.permission.Busy || r.trashWatchStarted {
		return
	}
	r.trashWatchStarted = true
	r.watchUninstalls()
}

func (r *Root) dismissPermission() {
	r.nextPermissionGeneration()
	r.permission.Open = false
	r.fdaRescanPending = false
	platform.HideFDADrop()
}

func (r *Root) nextPermissionGeneration() uint64 {
	gen := r.fdaSlot.Cancel()
	r.permission.Busy = false
	return gen
}

func (r *Root) resumeFDAScan() {
	if !r.fdaRescanPending || !r.dashboard.FullDiskAccess || r.busy() {
		return
	}
	// A permission transition needs one complete scan, even if a limited scan
	// was already running when access was granted. Never overlap that work.
	r.fdaRescanPending = false
	r.rescanAfterFDA()
}

func (r *Root) refreshUpdateChrome() {
	r.dashboard.UpdateLabel, r.dashboard.UpdateAttention = view.UpdateSidebarLabel(r.settings.Language, Version, r.update.Status, r.update.Checking)
}

func (r *Root) onVersionClick() {
	switch view.VersionClickKind(r.update.Status, r.update.Checking, r.updates != nil && r.updates.Enabled()) {
	case view.VersionClickInstall:
		r.requestInstallUpdate()
	case view.VersionClickOpen:
		if r.updates != nil {
			r.updates.OpenDialog()
		}
	case view.VersionClickCheck:
		r.checkUpdates()
		r.message("正在检查…", "Checking…")
	}
}

func (r *Root) checkUpdates() {
	if r.updates == nil {
		r.unavailable()
		return
	}
	r.updates.Check(true)
}
func (r *Root) requestInstallUpdate() {
	if r.updates == nil || r.closed {
		return
	}
	// Idle: install immediately. A running scan or clean confirms once, because
	// the helper quits this process. busy() is that task, not a second prompt.
	if r.updates.Install(r.busy(), false) {
		r.confirmInstallOverTask()
		return
	}
	r.update = r.updates.Snapshot()
	r.refreshUpdateChrome()
	r.changed()
}

// confirmInstallOverTask opens while r.job is still current. It uses confirmSeq
// and must not bump generation: scan completion is dropped when generation changes.
func (r *Root) confirmInstallOverTask() {
	if r.closed || r.confirming {
		return
	}
	r.confirming = true
	r.confirmation = view.ConfirmationDialog{
		Open: true, Language: r.settings.Language, ID: "update-install", Kind: view.ConfirmInstallUpdate,
		Title: core.SameText(r.tr("打断当前任务并安装更新？", "Interrupt current work and install the update?")),
		Body:  core.SameText(r.tr("扫描或清理仍在进行。安装更新会退出应用并中断这些任务。", "A scan or clean is still running. Installing will quit the app and interrupt that work.")),
	}
	r.skipAndClean = nil
	r.accept = func() {
		if r.updates == nil {
			return
		}
		r.updates.Install(true, true)
		r.update = r.updates.Snapshot()
		r.refreshUpdateChrome()
	}
	r.changed()
}

func (r *Root) installMenu() {
	if r.window == nil {
		return
	}
	item := func(zh, en string, fn func()) *mygo.MenuItem {
		return &mygo.MenuItem{Label: r.tr(zh, en), Click: func(*mygo.MenuItem, *mygo.Window) { fn() }}
	}
	// The app menu is the macOS idiom (系统菜单栏 + Cmd+Q). Windows and Linux draw an
	// application menu inside the window, which repeated the native caption as a second
	// title bar; those platforms reach every action from the page or the tray instead.
	if runtime.GOOS == "darwin" {
		// The recycle-bin and auto-check switches live on the Disk Lens page and in the
		// sidebar settings area; keeping them here too would be a second source of truth.
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{{Label: "QuickCleaner", Submenu: []*mygo.MenuItem{
			item("扫描当前页面", "Scan current page", r.Scan), item("停止当前任务", "Stop current task", r.Cancel),
			item("检查更新", "Check for updates", r.checkUpdates), item("权限", "Permissions", r.permissions),
			mygo.Separator(), {Role: mygo.RoleQuit},
		}}}))
	}
	if r.tray != nil && runtime.GOOS == "linux" {
		r.tray.SetMenu(r.trayMenu())
	}
}
