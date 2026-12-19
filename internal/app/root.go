// Package app owns the product lifecycle and turns presentation events into
// validated core work. Presentation state is confined to the MyGo main thread.
package app

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

const Version = "0.0.31"

type diskOwner interface {
	Load(context.Context, diskindex.VolumeID) (*diskindex.ScanResult, error)
	Close()
}

type rememberDiskOwner interface {
	Remember(context.Context, *diskindex.ScanResult) error
}

type pruneDiskOwner interface {
	PrunePaths(context.Context, diskindex.VolumeID, []string, diskindex.PruneProof) (*diskindex.ScanResult, bool, error)
}

type flushDiskOwner interface {
	Flush(context.Context) error
}

type rebindableDiskOwner interface {
	SetRebindHook(func(diskindex.VolumeID, *diskindex.SizeTree, *diskindex.SizeTree))
}

var diskOwnerFlushTimeout = 1500 * time.Millisecond

type Root struct {
	ctx        context.Context
	cancel     context.CancelFunc
	post       func(func())
	invalidate func()
	window     *mygo.Window
	closed     bool
	job        *work
	generation uint64
	settings   core.Settings
	save       func(core.Settings)
	record     func(string, []string, uint, uint, uint, uint64)
	active     view.View
	dashboard  view.Dashboard

	// quitting is set once a quit passes OnBeforeQuit. MyGo then closes every
	// window and abandons the quit if one refuses; the main window must not
	// hide to the tray then.
	quitting bool

	// windowHidden tracks the main window being hidden or minimized. The
	// status sampler runs only while statusWanted (Status page, window shown,
	// not paused); statusWake starts a sample when that becomes true.
	windowHidden bool

	dialogState
	junkState
	appsState
	diskState
	statusState
	trashWatchState
}

type dialogState struct {
	confirming        bool
	confirmSeq        uint64
	confirmation      view.ConfirmationDialog
	accept            func()
	skipAndClean      func()
	permission        view.PermissionDialog
	fdaSlot           taskSlot
	fdaRescanPending  bool
	rescanAfterFDA    func()
	hasFullDiskAccess func() bool
	updates           *view.UpdateController
	update            view.UpdateSnapshot
}

type junkState struct {
	junk            view.JunkPage
	junkBusy        map[string]core.Busy
	junkBusyGen     uint64
	junkBusySet     bool
	junkPrepareSlot taskSlot
	freed           uint64
	// Owner-app seams: process listing and quit requests stay replaceable so
	// tests never touch the user's real browsers.
	runningOwnerBusy func([]core.ScanTarget) map[string]core.Busy
	findRunningApps  func([]core.ScanItem) []core.RunningApp
	closeApps        func([]core.RunningApp, func() bool) []core.Text
}

type appsState struct {
	apps                 view.AppsPage
	dev                  view.DevEnvPage
	installed            []residuals.InstalledApp
	appIcons             map[string]*ui.Bitmap
	appIconSlot          taskSlot
	appIconTried         map[string]bool
	residual             residuals.ResidualScanResult
	residualApp          *residuals.InstalledApp
	residualAuthority    func(context.Context, residuals.InstalledApp, []residuals.ResidualItem) bool
	uninstallApp         func(residuals.InstalledApp) error
	cleanResiduals       func(context.Context, []residuals.ResidualItem, *cleaner.CleanProgress, ...string) core.CleanReport
	verifyResiduals      func(context.Context, []residuals.ResidualItem) ([]residuals.ResidualItem, error)
	measureDevStorage    func([]string) (core.AssetStorageSize, []core.AssetStorageSize)
	devMeasureSlot       taskSlot
	scanAppResiduals     func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error)
	orphanScan           func(context.Context) (*residuals.ResidualScanResult, error)
	bundleStillInstalled func(context.Context, string) (bool, bool)
	appsLoaded           bool
	devLoaded            bool
}

type diskState struct {
	disk               view.DiskPage
	declutter          view.DeclutterPage
	search             view.SearchPage
	listVolumes        func() []diskindex.VolumeID
	volumeSpace        func(diskindex.VolumeID) (total, free uint64, ok bool)
	systemMount        func() string
	tree               *diskindex.SizeTree
	treeStale          bool
	searchTrees        map[string]*diskindex.SizeTree
	searchTreeStale    map[string]bool
	diskOwner          diskOwner
	currentNode        uint32
	diskSelected       *diskindex.DiskSelectionState
	declutterAuthority map[string]core.ArbitraryTarget
	searchSlot         taskSlot
	searchDone         chan struct{}
	searchHeld         bool
	cleanArbitrary     func([]core.ArbitraryTarget, cleaner.Disposal, *cleaner.CleanProgress) core.CleanReport
}

type statusState struct {
	status        view.StatusPage
	fanSlot       taskSlot
	copiedSlot    taskSlot
	statusRefresh chan struct{}
	statusWanted  atomic.Bool
	statusWake    chan struct{}
}

// Trash-watch leftovers (macOS): apps the user uninstalled by hand while
// the app was running, waiting for the user to open the residual review.
// leftoverAlert is the floating detection panel; leftoverAlertSnapshot is
// what its content draws.
type trashWatchState struct {
	trashWatchStarted     bool
	watchUninstalls       func()
	surfaceAlert          func()
	trashWatch            *platform.FSDirWatch
	trashSeenMu           sync.Mutex
	trashSeen             map[string]bool
	trashLeftovers        []trayLeftover
	leftoverAlert         *mygo.Window
	leftoverAlertSnapshot view.LeftoverAlert
	tray                  *mygo.Tray
	popover               *mygo.Window
	trayController        *view.TrayOverviewController
	traySlot              taskSlot
}

type work struct {
	cancel   context.CancelFunc
	progress *cleaner.CleanProgress
	mutation bool
}

// NewRoot does not scan or persist. The host supplies a FIFO main-thread
// dispatcher; workers never write presentation snapshots directly.
func NewRoot(settings core.Settings, post func(func()), invalidate func()) *Root {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Root{ctx: ctx, cancel: cancel, post: post, invalidate: invalidate, settings: settings,
		save: func(s core.Settings) { s.Save() }, record: core.RecordHistory}
	r.diskSelected = diskindex.NewDiskSelectionState()
	r.declutterAuthority = map[string]core.ArbitraryTarget{}
	r.surfaceAlert = r.surfaceLeftoverAlert
	r.appIcons = map[string]*ui.Bitmap{}
	r.searchTrees = map[string]*diskindex.SizeTree{}
	r.searchTreeStale = map[string]bool{}
	r.trashSeen = map[string]bool{}
	r.watchUninstalls = r.startTrashWatch
	r.rescanAfterFDA = r.scanJunk
	r.hasFullDiskAccess = platform.HasFullDiskAccess
	r.residualAuthority = appResidualsAllowed
	r.uninstallApp = uninstallApp
	r.cleanResiduals = cleanResiduals
	r.verifyResiduals = verifyResiduals
	r.cleanArbitrary = core.CleanArbitraryItemsLeafGated
	r.listVolumes = platform.ListVolumes
	r.volumeSpace = platform.GetVolumeSpace
	r.systemMount = systemVolumeMount
	r.measureDevStorage = core.MeasureBatchStorage
	r.runningOwnerBusy = core.RunningOwnerBusy
	r.findRunningApps = core.FindRunningApps
	r.closeApps = func(apps []core.RunningApp, cancelled func() bool) []core.Text {
		return core.CloseRunningAppsForCleanup(apps, 4*time.Second, cancelled)
	}
	owner, _ := newDiskOwner(ctx)
	r.attachDiskOwner(owner)
	r.scanAppResiduals = func(ctx context.Context, app residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return scanAppResiduals(withAvailableSizes(ctx, owner, nil), app)
	}
	r.orphanScan = func(ctx context.Context) (*residuals.ResidualScanResult, error) {
		return scanOrphans(withAvailableSizes(ctx, owner, nil))
	}
	r.bundleStillInstalled = platform.BundleIsStillInstalled
	r.dashboard = view.Dashboard{Language: settings.Language, MacOS: runtime.GOOS == "darwin", Elevated: platform.IsElevated(), Version: "v" + Version, Cleanable: "0 B", Freed: "0 B"}
	r.junk = view.JunkPage{Platform: platformName(), Selected: map[string]bool{}, Expanded: map[core.CategoryID]bool{}, ReleaseEligible: map[string]bool{}, Exclusions: append([]string(nil), settings.Whitelist...)}
	r.apps = view.AppsPage{MacOS: runtime.GOOS == "darwin", Sort: residuals.DefaultAppSortState(), TotalSize: "0 B", FilteredSize: "0 B"}
	r.dev = view.DevEnvPage{Windows: runtime.GOOS == "windows", Selected: map[string]bool{}, Packages: map[string][]core.DevAssetItem{}, ChangedLabels: map[string]string{}}
	r.status.ExpandedGroups = map[string]bool{}
	r.disk.Windows, r.disk.ToRecycleBin = runtime.GOOS == "windows", settings.DeleteToRecycleBin
	r.declutter.Platform = platformName()
	r.declutter.ExpandedPhotoGroups = map[int]bool{}
	return r
}

func platformName() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}
func (r *Root) tr(zh, en string) string { return core.NewText(zh, en).Get(r.settings.Language) }
func (r *Root) changed() {
	if r.invalidate != nil {
		r.invalidate()
	}
}
func (r *Root) message(zh, en string) {
	r.dashboard.StatusText = r.tr(zh, en)
	r.dashboard.StatusZh, r.dashboard.StatusEn = zh, en
	r.changed()
}

// failure reports an error in the status line. A cancellation is the user's
// own request, so it gets localized wording instead of Go's "context canceled".
func (r *Root) failure(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) {
		r.message("已取消。", "Cancelled.")
		return
	}
	r.dashboard.StatusText = err.Error()
	r.changed()
}
func (r *Root) unavailable() {
	r.message("此操作尚未接入；未执行任何更改。", "This operation is not integrated yet; no changes were made.")
}
func (r *Root) busy() bool {
	return r.closed || r.confirming || r.permission.Open || r.permission.Busy || r.job != nil || r.update.Status.Kind == core.UpdateInstalling
}

func (r *Root) publish(fn func()) {
	r.post(func() {
		if !r.closed {
			fn()
			r.changed()
		}
	})
}

// start serializes product work, including command-based operations that cannot
// be interrupted safely. Cancel requests stop traversal, not already-issued I/O.
func (r *Root) start(mutation bool, progress *cleaner.CleanProgress, run func(context.Context) func()) bool {
	if r.busy() {
		return false
	}
	ctx, cancel := context.WithCancel(r.ctx)
	r.cancelJunkPrepare()
	r.generation++
	gen := r.generation
	r.job = &work{cancel: cancel, progress: progress, mutation: mutation}
	go func() {
		var finish func()
		var panicked any
		var stack []byte
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					panicked = rec
					stack = debug.Stack()
				}
			}()
			finish = run(ctx)
		}()
		if panicked != nil {
			core.LogPanic("worker", panicked, stack)
		}
		r.publish(func() {
			if gen != r.generation {
				return
			}
			r.job = nil
			defer r.resumeFDAScan()
			if panicked != nil {
				r.clearScanFlags()
				r.failure(fmt.Errorf("internal error: %v", panicked))
				cancel()
				return
			}
			if !mutation && ctx.Err() != nil {
				r.clearScanFlags()
				r.failure(ctx.Err())
				cancel()
				return
			}
			cancel()
			if finish != nil {
				finish()
			}
		})
	}()
	r.changed()
	return true
}

func (r *Root) clearScanFlags() {
	r.dashboard.Recycling, r.disk.Cleaning, r.declutter.Cleaning = false, false, false
	r.junk.Scanning, r.junk.Discovering = false, false
	r.apps.Scanning, r.apps.ResidualScanning = false, false
	r.dev.Scanning, r.dev.LoadingSite = false, ""
	r.disk.Scanning, r.search.Indexing = false, false
	r.declutter.Scanning = false
	// A prune that panicked never reaches releaseSearch.
	r.searchHeld = false
}

func (r *Root) cancelAsyncSlots() {
	r.fanSlot.Cancel()
	r.fdaSlot.Cancel()
	r.searchSlot.Cancel()
	r.appIconSlot.Cancel()
	r.devMeasureSlot.Cancel()
	r.junkPrepareSlot.Cancel()
	r.copiedSlot.Cancel()
	r.traySlot.Cancel()
}

func (r *Root) Cancel() {
	r.fdaRescanPending = false
	r.searchSlot.Cancel()
	r.search.Searching = false
	r.cancelJunkPrepare()
	if r.job != nil {
		r.job.cancel()
		if r.job.progress != nil {
			r.job.progress.RequestCancel()
		}
		r.message("正在停止；已发出的系统操作可能需要等待。", "Stopping; an already-issued native operation may need to finish.")
	}
}

func (r *Root) Close() {
	if r.closed {
		return
	}
	r.closed = true
	r.cancel()
	r.cancelAsyncSlots()
	if r.job != nil {
		r.job.cancel()
		if r.job.progress != nil {
			r.job.progress.RequestCancel()
		}
	}
	if r.trashWatch != nil {
		r.trashWatch.Close()
	}
	if r.diskOwner != nil {
		if flusher, ok := r.diskOwner.(flushDiskOwner); ok {
			// Derive from Background so an already-cancelled r.ctx does not
			// immediately abort draining queued incremental delta writes.
			ctx, cancel := context.WithTimeout(context.Background(), diskOwnerFlushTimeout)
			_ = flusher.Flush(ctx)
			cancel()
		}
		r.diskOwner.Close()
	}
	if r.updates != nil {
		r.updates.Close()
	}
	if r.trayController != nil {
		r.trayController.Close()
	}
	if r.popover != nil {
		r.popover.Destroy()
	}
	if r.leftoverAlert != nil {
		r.leftoverAlert.Destroy()
	}
	if r.tray != nil {
		r.tray.Destroy()
	}
	core.SyncProductLog()
}

func (r *Root) ask(title, detail string, accept func()) {
	r.askKind(view.ConfirmDelete, title, detail, accept)
}

func (r *Root) askConfirm(kind view.ConfirmationKind, title, body, detail core.Text, accept func()) {
	if r.busy() {
		return
	}
	r.openConfirmation(kind, title, body, detail, accept)
}

// The update prompt can interrupt a running job, but every prompt supersedes
// an unfinished owner check and needs its own identity for delayed responses.
func (r *Root) openConfirmation(kind view.ConfirmationKind, title, body, detail core.Text, accept func()) {
	r.cancelJunkPrepare()
	r.confirming = true
	r.confirmSeq++
	r.confirmation = view.ConfirmationDialog{
		Open:     true,
		Language: r.settings.Language,
		ID:       fmt.Sprint(r.confirmSeq),
		Kind:     kind,
		Title:    title,
		Body:     body,
		Detail:   detail,
	}
	r.accept = accept
	r.skipAndClean = nil
	r.changed()
}

func (r *Root) askKind(kind view.ConfirmationKind, title, detail string, accept func()) {
	r.askConfirm(kind, core.SameText(title), core.Text{}, core.SameText(detail), accept)
}

func (r *Root) resolveConfirmation(id string, accepted bool) {
	if r.closed || !r.confirming || id != r.confirmation.ID {
		return
	}
	fn := r.accept
	r.accept = nil
	r.skipAndClean = nil
	r.confirming = false
	r.confirmation.Open = false
	if accepted && fn != nil {
		fn()
	}
	r.changed()
}

func (r *Root) skipConfirmation(id string) {
	if r.closed || !r.confirming || id != r.confirmation.ID {
		return
	}
	fn := r.skipAndClean
	r.accept = nil
	r.skipAndClean = nil
	r.confirming = false
	r.confirmation.Open = false
	if fn != nil {
		fn()
	}
	r.changed()
}

func (r *Root) Navigate(v view.View) {
	if r.closed || v > view.Search {
		return
	}
	r.active = v
	switch v {
	case view.Junk:
		if !r.junk.Scanned && !r.busy() {
			r.scanJunk()
		}
	case view.Apps:
		if !r.appsLoaded && !r.busy() {
			r.scanApps()
		}
	case view.Disk:
		if !r.disk.Loaded && r.disk.Error == "" && !r.busy() {
			r.scanDisk()
		}
	case view.Search:
		if !r.busy() {
			r.scanSearch(false)
		}
	}
	r.changed()
}

func (r *Root) Scan() {
	if r.busy() {
		return
	}
	switch r.active {
	case view.Apps:
		if r.apps.Tab == view.AppsPageDevEnvironments {
			r.scanDev()
		} else {
			r.scanApps()
		}
	case view.Disk:
		r.scanDisk()
	case view.Search:
		// A refresh reloads every volume through the shared owner (USN / FSEvents
		// replay). Without an owner, drop cached trees so all mounts reload.
		if r.diskOwner == nil {
			r.searchTrees = map[string]*diskindex.SizeTree{}
			r.searchTreeStale = map[string]bool{}
			r.syncSearchStale()
		}
		r.scanSearch(true)
	case view.Declutter:
		r.scanDeclutter()
	default:
		r.scanJunk()
	}
}

func (r *Root) Render(c *ui.Context) {
	r.syncStatusSampling()
	defer r.renderDialogs(c)
	l := r.settings.Language
	r.dashboard.Language = l
	r.dashboard.Scanning = r.junk.Scanning || r.junk.Discovering || r.apps.Scanning || r.dev.Scanning || r.disk.Scanning || r.declutter.Scanning || r.search.Indexing
	r.dashboard.Cleaning = r.job != nil && r.job.mutation
	r.dashboard.Stop = r.Cancel
	r.dashboard.CleanProgress = nil
	if r.job != nil && r.job.progress != nil {
		snap := r.job.progress.Snapshot()
		r.dashboard.CleanProgress = &snap
	}
	r.dashboard.StatusTab = r.status.Tab
	r.junk.Language, r.apps.Language, r.dev.Language, r.status.Language, r.disk.Language, r.declutter.Language, r.search.Language = l, l, l, l, l, l, l
	a := view.DashboardActions{Navigate: r.Navigate, Scan: r.Scan, SetLanguage: func(l view.Language) {
		r.settings.Language = l
		r.save(r.settings)
		r.installMenu()
		r.refreshUpdateChrome()
		r.changed()
	}, OpenPermissions: r.permissions, CheckUpdates: r.onVersionClick,
		SetStatusTab: func(t view.StatusTab) { r.status.Tab = t }, ToggleMonitoring: func() {
			r.dashboard.MonitoringPaused = !r.dashboard.MonitoringPaused
			r.syncStatusSampling()
			if !r.dashboard.MonitoringPaused {
				r.refreshStatus()
			}
		}}
	if r.active == view.Overview {
		r.dashboard.Render(c, a)
		return
	}
	r.dashboard.RenderPage(c, r.active, a, func() {
		switch r.active {
		case view.Junk:
			r.junk.RenderContent(c, r.junkActions())
		case view.Apps:
			page := r.apps
			if r.confirming || r.permission.Open || r.updates != nil && r.update.ShowDialog {
				page.ResidualsOpen = false
			}
			page.RenderContent(c, r.appsActions())
		case view.Status:
			r.status.RenderContent(c, r.statusActions())
		case view.Disk:
			r.disk.RenderContent(c, r.diskActions())
		case view.Declutter:
			r.declutter.RenderContent(c, r.declutterActions())
		case view.Search:
			r.search.RenderContent(c, r.searchActions())
		}
	})
}

func (r *Root) permissions() {
	if runtime.GOOS == "darwin" {
		r.permission.Open = true
		r.permission.DontAsk = r.settings.MacOSFDADismissed
		r.checkPermission()
		return
	}
	if runtime.GOOS == "windows" {
		r.ask(r.tr("请求管理员权限", "Request administrator access"), r.tr("将重新启动并保留原始用户上下文。", "Relaunch preserving the original user context."), func() { go platform.RelaunchAsAdminIfNeeded() })
		return
	}
	r.unavailable()
}

func (r *Root) reveal(path string) {
	if path != "" {
		go mygo.Shell.ShowItemInFolder(path)
	}
}
func (r *Root) open(path string) {
	if path != "" {
		go func() { err := mygo.Shell.OpenPath(path); r.publish(func() { r.failure(err) }) }()
	}
}
func (r *Root) copy(path string) {
	mygo.Clipboard.WriteText(path)
	if path == "" {
		return
	}
	if r.active == view.Declutter {
		r.message(fmt.Sprintf("已复制路径: %s", path), fmt.Sprintf("Copied path: %s", path))
		return
	}
	r.message("路径已复制", "Path copied")
}

func confirmScope(r *Root, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	shown := paths
	if len(shown) > 12 {
		shown = paths[:12]
	}
	list := strings.Join(shown, "\n")
	if len(paths) > len(shown) {
		return "\n\n" + r.tr(
			fmt.Sprintf("范围（共 %d 项，列出前若干）：\n%s", len(paths), list),
			fmt.Sprintf("Scope (%d items, first shown):\n%s", len(paths), list),
		)
	}
	return "\n\n" + r.tr("范围：\n"+list, "Scope:\n"+list)
}

func disposalDetail(r *Root, recycle bool) string {
	if recycle {
		return r.tr("删除方式：移入回收站，可在回收站恢复。", "Deletion method: move to the Recycle Bin; items can be restored from there.")
	}
	return r.tr("删除方式：永久删除，不进入回收站，删除后无法恢复。请确认没有重要数据。", "Deletion method: permanently delete; files do not go to the Recycle Bin and cannot be recovered. Make sure nothing important is selected.")
}

func targetDetails(paths []string) string { return strings.Join(paths, "\n") }
func resultMessage(ok uint, failed int, skipped uint) string {
	return fmt.Sprintf("OK: %d · Failed: %d · Skipped: %d", ok, failed, skipped)
}
