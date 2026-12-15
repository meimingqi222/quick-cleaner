package app

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func (r *Root) scanJunk() {
	if r.busy() {
		return
	}
	home, ok := platform.UserHome()
	if !ok {
		r.message("无法确定原始用户目录。", "Original user home is unavailable.")
		return
	}
	lastBrew := r.settings.BrewCleanupAt
	// Snapshot indexes on the caller thread. The worker must not read them later.
	// Unelevated Windows passes no acquire, so this scan cannot open $MFT.
	indexes := volumeIndexes(r)
	elevated := runtime.GOOS == "windows" && platform.IsElevated()
	// Share the persistent disk index with the disk lens and file search on
	// macOS and elevated Windows: it builds once and incremental replays refresh
	// it across scans. Owner creation only opens the cache directory; the scan
	// walks live if it fails.
	if (runtime.GOOS == "darwin" || elevated) && r.diskOwner == nil {
		if owner, err := newDiskOwner(r.ctx); err == nil {
			r.attachDiskOwner(owner)
		} else {
			log.Printf("磁盘索引不可用，垃圾扫描退回遍历通道：%v", err)
		}
	}
	owner := r.diskOwner
	r.junk.CleanBanner = nil
	r.junk.FailedDetails = nil
	r.junk.ShowFailedDetails = false
	r.junk.Scanning = true
	r.message("正在扫描可清理内容…", "Scanning for cleanable content…")
	r.start(false, nil, func(ctx context.Context) func() {
		rules, err := rules.CurrentRules()
		if err != nil {
			return func() { r.junk.Scanning = false; r.failure(err) }
		}
		providers := []func() []core.ScanTarget{func() []core.ScanTarget { return core.DockerScanTargets(rules) }}
		if runtime.GOOS == "darwin" {
			providers = append(providers, func() []core.ScanTarget { return core.MacOSSnapshotTargets(rules) }, func() []core.ScanTarget { return core.BrewScanTargets(rules, lastBrew) })
		}
		finishNative := startJunkProviders(ctx, providers...)
		fsTargets := core.FilesystemScanTargets(rules, core.UserRuleRoots(home), platformName())
		volumes := platform.ListVolumes()
		planT0 := time.Now()
		// Collect native providers (docker/tmutil/brew) concurrently with disk
		// index preparation so slow subprocesses do not block index loading.
		nativeReady := make(chan []core.ScanTarget, 1)
		busyDone := make(chan map[string]core.Busy, 1)
		go func() {
			native := finishNative()
			all := make([]core.ScanTarget, 0, len(fsTargets)+len(native))
			all = append(all, fsTargets...)
			all = append(all, native...)
			nativeReady <- native
			busyPaths := make([]string, len(all))
			for i := range all {
				busyPaths[i] = all[i].Path
			}
			// Badges may arrive after a successful scan cancels its worker context.
			// Tie the probe to app shutdown; armJunkBusy rejects older generations.
			busy := core.DetectInUseContext(r.ctx, busyPaths)
			for path, b := range r.runningOwnerBusy(all) {
				if _, exists := busy[path]; !exists {
					busy[path] = b
				}
			}
			busyDone <- busy
		}()
		r.armJunkBusy(busyDone)
		plan, acquiredTrees := prepareJunkIndexPlan(ctx, runtime.GOOS, elevated, owner, home, volumes, indexes, fsTargets)
		log.Printf("阶段零索引就绪：%s（acquired=%v）", time.Since(planT0).Round(time.Millisecond), plan.Acquired != nil)
		targets := append(fsTargets[:len(fsTargets):len(fsTargets)], <-nativeReady...)
		fixedT0 := time.Now()
		cats := core.ScanFixed(ctx, targets, plan.Query)
		log.Printf("阶段一 ScanFixed 完成：%s", time.Since(fixedT0).Round(time.Millisecond))
		var discovered []core.ScanItem
		partial := false
		if ctx.Err() == nil {
			// Ownership of cats transfers to the main thread. Discovery returns a
			// separate slice; no worker may merge into the published categories.
			acquired := plan.Acquired
			r.publish(func() {
				if ctx.Err() != nil {
					return
				}
				if acquired != nil {
					r.rememberJunkIndex(acquired)
				}
				r.junk.Categories = cats
				r.junk.Scanned = true
				r.junk.Scanning, r.junk.Discovering = false, true
				r.selectJunk(view.JunkRecommended)
				r.junkSummary()
				r.applyReadyJunkBusy()
				r.message(fmt.Sprintf("系统垃圾扫描完成，共 %s；正在后台检索项目构建产物…", r.dashboard.Cleanable), fmt.Sprintf("System junk scanned — %s; still looking for build artifacts…", r.dashboard.Cleanable))
			})
			discoverStarted := time.Now()
			if plan.Query == nil {
				log.Printf("没有可用索引，发现式扫描走遍历通道（慢得多）")
			}
			discovered, partial = plan.DiscoverWithin(ctx, rules, core.DiscoveryBudget)
			discovered = core.DropVanishedDiscovered(discovered)
			channel := "索引"
			if plan.Query == nil {
				channel = "遍历"
			}
			var discoveredBytes uint64
			for _, item := range discovered {
				discoveredBytes += item.Size
			}
			discoverElapsed := time.Since(discoverStarted)
			log.Printf("发现式扫描走 %s 通道：%s，%d 条", channel, discoverElapsed, len(discovered))
			log.Printf("阶段二 scan_discovered 完成：%s，%d 条，合计 %s", time.Since(discoverStarted), len(discovered), core.FmtSize(discoveredBytes))
		}
		cancelled := ctx.Err()
		return func() {
			r.junk.Scanning, r.junk.Discovering = false, false
			for _, tree := range acquiredTrees() {
				r.rememberJunkIndex(tree)
			}
			if cancelled != nil {
				r.failure(cancelled)
				return
			}
			core.MergeDiscovered(r.junk.Categories, discovered, partial)
			for _, item := range discovered {
				if _, exists := r.junk.Selected[item.Path]; !exists {
					r.junk.Selected[item.Path] = item.Recommended
				}
			}
			r.junkSummary()
			r.applyReadyJunkBusy()
			core.ReleaseMemoryToOS()
			r.message(fmt.Sprintf("扫描完成，共发现 %s 可清理", r.dashboard.Cleanable), fmt.Sprintf("Scan complete — %s cleanable", r.dashboard.Cleanable))
		}
	})
}

// armJunkBusy posts the occupancy result back to the main thread. The scan
// generation is read there, after start has stored it. Badges arrive late on
// purpose: occupancy never gates publishing, recommendation or selection.
func (r *Root) armJunkBusy(busyDone <-chan map[string]core.Busy) {
	r.publish(func() {
		gen := r.generation
		go func() {
			busy := <-busyDone
			r.publish(func() {
				if gen != r.generation {
					return
				}
				r.junkBusy = busy
				r.junkBusyGen = gen
				r.junkBusySet = true
				r.applyReadyJunkBusy()
			})
		}()
	})
}

func (r *Root) applyReadyJunkBusy() {
	if r.junkBusySet && r.junkBusyGen == r.generation && r.junk.Scanned {
		core.ApplyBusy(r.junk.Categories, r.junkBusy)
	}
}

// prepareJunkIndexPlan builds the volume-index plan for Smart Clean.
// On macOS it refreshes "/" via owner.Load (FSEvents replay). On elevated
// Windows with an owner it avoids pre-seeding stale-in-time searchTrees so
// BeginJunkIndex and Discover always replay USN changes through owner.Load,
// rejecting Stale results. Unelevated Windows never receives an acquire
// callback and therefore never opens $MFT.
func prepareJunkIndexPlan(
	ctx context.Context,
	goos string,
	elevated bool,
	owner diskOwner,
	home string,
	volumes []diskindex.VolumeID,
	cachedIndexes []*diskindex.SizeTree,
	targets []core.ScanTarget,
) (core.JunkIndex, func() []*diskindex.SizeTree) {
	indexes := cachedIndexes
	var acquiredMu sync.Mutex
	var acquiredTrees []*diskindex.SizeTree
	recordAcquired := func(tree *diskindex.SizeTree) {
		if tree == nil {
			return
		}
		acquiredMu.Lock()
		acquiredTrees = append(acquiredTrees, tree)
		acquiredMu.Unlock()
	}
	var acquiredTree *diskindex.SizeTree
	if goos == "darwin" && owner != nil {
		root := diskindex.VolumeFromMountPoint("/")
		for _, v := range volumes {
			if v.MountPoint() == "/" {
				root = v
				break
			}
		}
		indexes, acquiredTree = refreshJunkVolumeIndex(ctx, owner, root, indexes)
		recordAcquired(acquiredTree)
	}
	// Every tree acquire parses is recorded so the scan's finish can share it
	// with the disk lens and file search instead of letting it die inside the
	// plan. Acquires run in parallel during discovery.
	var acquire func(context.Context, diskindex.VolumeID) (*diskindex.SizeTree, error)
	if elevated {
		if owner != nil {
			indexes = nil
		}
		acquire = func(ctx context.Context, v diskindex.VolumeID) (*diskindex.SizeTree, error) {
			tree, err := acquireFreshVolumeIndex(ctx, owner, v)
			if err != nil || tree == nil {
				return nil, err
			}
			recordAcquired(tree)
			return tree, nil
		}
	}
	plan := core.BeginJunkIndex(ctx, elevated, home, volumes, indexes, targets, acquire)
	if plan.Acquired == nil && acquiredTree != nil {
		plan.Acquired = acquiredTree
	}
	return plan, func() []*diskindex.SizeTree {
		acquiredMu.Lock()
		defer acquiredMu.Unlock()
		return append([]*diskindex.SizeTree(nil), acquiredTrees...)
	}
}

func refreshJunkVolumeIndex(ctx context.Context, owner diskOwner, root diskindex.VolumeID, indexes []*diskindex.SizeTree) ([]*diskindex.SizeTree, *diskindex.SizeTree) {
	start := time.Now()
	tree, err := acquireFreshVolumeIndex(ctx, owner, root)
	if err != nil {
		log.Printf("整盘索引加载失败，本次垃圾扫描退回遍历通道：%v", err)
	}
	log.Printf("整盘索引加载/更新完成：%s（acquired=%v）", time.Since(start).Round(time.Millisecond), tree != nil)
	if tree == nil {
		return dropMountIndexes(indexes, root.MountPoint()), nil
	}
	return prioritizeJunkIndex(indexes, tree), tree
}

// acquireFreshVolumeIndex loads a volume snapshot for Smart Clean and rejects
// stale caches so cleanup discovery falls back to live traversal instead of
// trusting an outdated snapshot.
func acquireFreshVolumeIndex(ctx context.Context, owner diskOwner, v diskindex.VolumeID) (*diskindex.SizeTree, error) {
	var result *diskindex.ScanResult
	var err error
	if owner != nil {
		result, err = owner.Load(ctx, v)
	} else {
		result, err = scanNativeVolume(ctx, v)
	}
	if err != nil || result == nil || result.Tree == nil || result.Stale || result.Incomplete {
		return nil, err
	}
	return result.Tree, nil
}

func volumeIndexes(r *Root) []*diskindex.SizeTree {
	seen := map[*diskindex.SizeTree]bool{}
	var out []*diskindex.SizeTree
	add := func(tree *diskindex.SizeTree) {
		if tree == nil || seen[tree] {
			return
		}
		seen[tree] = true
		out = append(out, tree)
	}
	if r.tree != nil && !r.treeStale {
		add(r.tree)
	}
	for mount, tree := range r.searchTrees {
		if r.searchTreeStale[mount] {
			continue
		}
		add(tree)
	}
	return out
}

func pathUnder(path, root string) bool {
	return cleaner.AtOrUnder(cleaner.Norm(path), cleaner.Norm(root))
}

func (r *Root) dropExcludedJunk(path string) int {
	removed := 0
	for i := range r.junk.Categories {
		cat := &r.junk.Categories[i]
		before := len(cat.Items)
		kept := cat.Items[:0]
		for _, item := range cat.Items {
			if pathUnder(item.Path, path) {
				delete(r.junk.Selected, item.Path)
				continue
			}
			if pathUnder(path, item.Path) && item.Recommended {
				item.Recommended = false
				delete(r.junk.Selected, item.Path)
			}
			kept = append(kept, item)
		}
		cat.Items = kept
		removed += before - len(cat.Items)
		if len(cat.Items) != before {
			var total uint64
			for _, item := range cat.Items {
				total += item.Size
			}
			cat.TotalSize = total
		}
	}
	return removed
}

func (r *Root) junkSummary() {
	var bytes uint64
	var n int
	for _, c := range r.junk.Categories {
		for _, item := range c.Items {
			r.junk.ReleaseEligible[item.Path] = core.CacheReleaseEligible(item)
			if !item.CleanupAvailable() {
				delete(r.junk.Selected, item.Path)
			}
		}
		cleanable := c.CleanableSize()
		bytes += cleanable
		if cleanable > 0 {
			n++
		}
	}
	r.dashboard.Scanned = r.junk.Scanned
	r.dashboard.HasJunk = bytes > 0
	r.dashboard.Cleanable = core.FmtSize(bytes)
	r.dashboard.Categories = n
	match := true
	for _, c := range r.junk.Categories {
		for _, i := range c.Items {
			if r.junk.Selected[i.Path] != i.Recommended {
				match = false
			}
		}
	}
	r.junk.RecommendedSelected = match
}

func (r *Root) selectJunk(mode view.JunkSelection) {
	if r.job != nil && r.job.mutation || r.confirming {
		return
	}
	r.cancelJunkPrepare()
	for _, c := range r.junk.Categories {
		for _, i := range c.Items {
			if !i.CleanupAvailable() {
				delete(r.junk.Selected, i.Path)
				continue
			}
			switch mode {
			case view.JunkRecommended:
				r.junk.Selected[i.Path] = i.Recommended
			case view.JunkAll:
				r.junk.Selected[i.Path] = true
			case view.JunkInvert:
				r.junk.Selected[i.Path] = !r.junk.Selected[i.Path]
			case view.JunkNone:
				r.junk.Selected[i.Path] = false
			}
		}
	}
	r.junkSummary()
}

func (r *Root) junkActions() view.JunkPageActions {
	return view.JunkPageActions{
		Rescan:         r.scanJunk,
		ToggleExpanded: func(id core.CategoryID) { r.junk.Expanded[id] = !r.junk.Expanded[id] },
		ToggleCategory: func(id core.CategoryID) {
			if r.busy() {
				return
			}
			for _, c := range r.junk.Categories {
				if c.Category != id {
					continue
				}
				r.cancelJunkPrepare()
				all := true
				for _, i := range c.Items {
					if i.CleanupAvailable() {
						all = all && r.junk.Selected[i.Path]
					}
				}
				for _, i := range c.Items {
					r.junk.Selected[i.Path] = i.CleanupAvailable() && !all
				}
			}
			r.junkSummary()
		},
		ToggleItem: func(path string) {
			if !r.busy() {
				for _, category := range r.junk.Categories {
					for _, item := range category.Items {
						if item.Path == path && item.CleanupAvailable() {
							r.cancelJunkPrepare()
							r.junk.Selected[path] = !r.junk.Selected[path]
							r.junkSummary()
							return
						}
					}
				}
			}
		}, Select: r.selectJunk,
		ToggleExclusions:    func() { r.junk.ShowExclusions = !r.junk.ShowExclusions },
		DismissBanner:       func() { r.junk.CleanBanner = nil; r.changed() },
		ToggleFailedDetails: func() { r.junk.ShowFailedDetails = !r.junk.ShowFailedDetails },
		Exclude: func(path string) {
			if r.busy() || core.IsVirtualPath(path) {
				return
			}
			if !slices.Contains(r.settings.Whitelist, path) {
				r.cancelJunkPrepare()
				r.settings.Whitelist = append(r.settings.Whitelist, path)
				cleaner.ReloadWhitelist(r.settings.Whitelist)
				r.save(r.settings)
				r.junk.Exclusions = append([]string(nil), r.settings.Whitelist...)
				removed := r.dropExcludedJunk(path)
				delete(r.junk.Selected, path)
				r.junkSummary()
				r.message(fmt.Sprintf("已加入排除清单，所有清理都会跳过此路径（已从列表移走 %d 条）", removed), fmt.Sprintf("Added to exclusions — all cleanup will skip this path (%d items removed from the list)", removed))
			}
		},
		RemoveExclusion: func(path string) {
			if r.busy() {
				return
			}
			r.cancelJunkPrepare()
			r.settings.Whitelist = slices.DeleteFunc(r.settings.Whitelist, func(p string) bool { return p == path })
			cleaner.ReloadWhitelist(r.settings.Whitelist)
			r.save(r.settings)
			r.junk.Exclusions = append([]string(nil), r.settings.Whitelist...)
			r.message("已移除该排除项，此路径将在下次扫描后按普通路径处理", "Removed from exclusions — this path will be scanned again next time")
		},
		RequestClean: r.requestJunkClean,
	}
}

// The owner probe captures a selection. A later user action must invalidate
// that snapshot even if the UI is idle again when the probe finishes.
func (r *Root) cancelJunkPrepare() {
	if r.junk.Preparing {
		r.junkPrepareSlot.Cancel()
		r.junk.Preparing = false
	}
}

func (r *Root) requestJunkClean() {
	if r.busy() || !r.junk.Scanned || r.junk.Preparing {
		return
	}
	var items []core.ScanItem
	droppedUnavailable := 0
	for _, c := range r.junk.Categories {
		for _, item := range c.Items {
			if !r.junk.Selected[item.Path] {
				continue
			}
			if !item.CleanupAvailable() {
				delete(r.junk.Selected, item.Path)
				droppedUnavailable++
				continue
			}
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		if droppedUnavailable > 0 {
			r.message(fmt.Sprintf("%d 个勾选项当前不可清理，已跳过", droppedUnavailable), fmt.Sprintf("%d selected items are currently unavailable; skipped", droppedUnavailable))
		}
		return
	}
	// Listing owner processes and sampling lock handles are system I/O: keep
	// them off the UI thread, and drop the answer if anything else started meanwhile.
	r.junk.Preparing = true
	r.changed()
	find := r.findRunningApps
	r.junkPrepareSlot.Run(r, "junk-prepare", func(context.Context) func() {
		apps := find(items)
		return func() {
			r.junk.Preparing = false
			if r.busy() {
				return
			}
			if len(apps) == 0 {
				r.runJunkClean(items, nil, false)
				return
			}
			r.confirmCloseOwnerApps(items, apps)
		}
	}, func(rec any) {
		r.junk.Preparing = false
		r.failure(fmt.Errorf("internal error: %v", rec))
	})
}

// confirmCloseOwnerApps asks when running applications use selected cleanup items.
// Checked apps are asked to quit before cleaning; unchecked apps stay open and
// their items remain unselected in the list.
func (r *Root) confirmCloseOwnerApps(items []core.ScanItem, apps []core.RunningApp) {
	title := core.NewText(
		fmt.Sprintf("发现 %d 个应用正在使用所选清理项", len(apps)),
		fmt.Sprintf("%d running apps are using selected cleanup items", len(apps)),
	)
	body := core.NewText(
		"关闭勾选的应用后继续清理；未勾选的应用将保持运行，本次跳过与其关联的所选清理项。",
		"Close checked apps before cleaning. Unchecked apps stay open, and their associated selected cleanup items are skipped this time.",
	)
	r.askConfirm(view.ConfirmCloseApps, title, body, core.Text{}, func() {
		r.runJunkClean(items, apps, false)
	})
	r.skipAndClean = func() {
		r.runJunkClean(items, apps, true)
	}
	for _, app := range apps {
		r.confirmation.Apps = append(r.confirmation.Apps, view.ConfirmApp{
			Name:    app.Name.Get(r.settings.Language),
			Size:    core.FmtSize(app.Bytes),
			Checked: true,
		})
	}
}

func (r *Root) toggleConfirmApp(id string, index int) {
	if !r.confirming || id != r.confirmation.ID || index < 0 || index >= len(r.confirmation.Apps) {
		return
	}
	r.confirmation.Apps[index].Checked = !r.confirmation.Apps[index].Checked
	r.changed()
}

func (r *Root) toggleAllConfirmApps(id string) {
	if !r.confirming || id != r.confirmation.ID || len(r.confirmation.Apps) == 0 {
		return
	}
	all := true
	for _, app := range r.confirmation.Apps {
		if !app.Checked {
			all = false
			break
		}
	}
	for i := range r.confirmation.Apps {
		r.confirmation.Apps[i].Checked = !all
	}
	r.changed()
}

func (r *Root) runJunkClean(items []core.ScanItem, apps []core.RunningApp, skipAllApps bool) {
	// resolveConfirmation/skipConfirmation closes the dialog while keeping its
	// last snapshot, so the boxes the user left checked are still readable here.
	var closing []core.RunningApp
	skipped := map[string]bool{}
	skippedBusy := map[string]core.Busy{}
	var skippedNames []string
	for i, app := range apps {
		if !skipAllApps && i < len(r.confirmation.Apps) && r.confirmation.Apps[i].Checked {
			closing = append(closing, app)
			continue
		}
		appName := app.Name.Get(r.settings.Language)
		skippedNames = append(skippedNames, appName)
		for _, path := range app.Paths {
			skipped[path] = true
			delete(r.junk.Selected, path)
			skippedBusy[path] = core.Busy{App: appName}
		}
	}
	if len(skippedBusy) > 0 {
		core.ApplyBusy(r.junk.Categories, skippedBusy)
	}
	var targets []core.CleanTarget
	var paths []string
	var bytes, files uint64
	for _, item := range items {
		if skipped[item.Path] {
			continue
		}
		targets = append(targets, item.CleanTarget())
		paths = append(paths, item.Path)
		bytes += item.Size
		files += item.FileCount
	}
	appNote := func() string {
		if len(skippedNames) == 0 {
			return ""
		}
		return r.tr(
			fmt.Sprintf("「%s」正在运行，关联的 %d 个所选清理项本次跳过", strings.Join(skippedNames, "」、「"), len(items)-len(targets)),
			fmt.Sprintf("%s still running; %d associated selected cleanup items skipped", strings.Join(skippedNames, ", "), len(items)-len(targets)),
		)
	}
	if len(targets) == 0 {
		r.junkSummary()
		r.junk.CleanBanner = &view.JunkCleanBanner{SkippedActive: len(skippedNames) > 0}
		r.dashboard.StatusText = appNote()
		r.changed()
		return
	}
	r.junk.CleanBanner = nil
	r.junk.FailedDetails = nil
	r.junk.ShowFailedDetails = false
	p := cleaner.NewCleanProgress(files, bytes)
	r.junk.Cleaning = true
	r.message(fmt.Sprintf("正在清理 %d 项…", len(paths)), fmt.Sprintf("Cleaning %d items…", len(paths)))
	if len(closing) > 0 {
		r.message("正在关闭勾选的应用，完成后开始清理…", "Closing selected apps before cleanup…")
	}
	closeApps := r.closeApps
	treeSnapshots := r.snapshotLoadedTrees()
	owner := r.diskOwner
	diskLoaded, diskVolume, space := r.disk.Loaded, r.disk.Volume, r.volumeSpace
	r.start(true, p, func(ctx context.Context) func() {
		var stillRunning []core.Text
		if len(closing) > 0 {
			stillRunning = closeApps(closing, p.Cancelled)
		}
		leftOut := map[string]bool{}
		for _, app := range closing {
			for _, name := range stillRunning {
				if name.Get(core.English) == app.Name.Get(core.English) {
					for _, path := range app.Paths {
						leftOut[path] = true
					}
				}
			}
		}
		var ready []core.CleanTarget
		var readyPaths []string
		var report core.CleanReport
		for _, target := range targets {
			if leftOut[target.Path] {
				report.Record(target.Path, cleaner.CleanSkipped)
			} else {
				ready = append(ready, target)
				readyPaths = append(readyPaths, target.Path)
			}
		}
		if len(closing) > 0 {
			r.publish(func() {
				if len(stillRunning) > 0 {
					r.message("部分应用仍未退出，已跳过关联的所选清理项；正在清理其余项目…", "Some apps are still running; their associated selected cleanup items were skipped. Cleaning other items…")
				} else {
					r.message("应用已退出，正在清理…", "Apps have exited. Cleaning…")
				}
			})
		}
		report.Merge(core.CleanTargets(ready, p))
		var prunedTrees map[*diskindex.SizeTree]*diskindex.ScanResult
		var volTotal, volFree uint64
		volSpaceOK := false
		if !p.Cancelled() && len(treeSnapshots) > 0 {
			// Prune confirmed-gone cleaned paths off the UI thread (P128) inside
			// the same worker so no second mutation job re-locks busy/quitBlocked.
			prunedTrees = pruneSnapshotsForCleanedTargets(ctx, p.Cancelled, owner, ready, treeSnapshots)
			if len(prunedTrees) > 0 && diskLoaded && diskVolume.Mount != "" {
				volTotal, volFree, volSpaceOK = space(diskVolume)
			}
		}
		return func() {
			r.junk.Cleaning = false
			// Cancellation leaves unattempted targets in the snapshot. Do not
			// infer success from their absence in the failure list.
			r.finishCleanup("clean", paths, report, p)
			if r.junk.CleanBanner != nil && (len(skippedNames) > 0 || len(stillRunning) > 0) {
				r.junk.CleanBanner.SkippedActive = true
			}
			for path := range leftOut {
				delete(r.junk.Selected, path)
			}
			var notes []string
			if note := appNote(); note != "" {
				notes = append(notes, note)
			}
			if len(stillRunning) > 0 {
				var names []string
				for _, name := range stillRunning {
					names = append(names, name.Get(r.settings.Language))
				}
				notes = append(notes, r.tr(
					fmt.Sprintf("「%s」强制结束后仍未确认退出，关联的所选清理项本次已跳过", strings.Join(names, "」、「")),
					fmt.Sprintf("%s could not be confirmed stopped after force termination; its associated selected cleanup items were skipped", strings.Join(names, ", ")),
				))
			}
			if len(notes) > 0 {
				sep := r.tr("；", "; ")
				r.dashboard.StatusText += sep + strings.Join(notes, sep)
			}
			if p.Cancelled() {
				r.junk.Scanned = false
				r.junkSummary()
				return
			}
			r.applyJunkCleanResult(readyPaths, report)
			r.junkSummary()
			if len(prunedTrees) > 0 {
				r.applyPrunedTreeMap(prunedTrees)
			}
			if volSpaceOK {
				r.setVolumeSpace(diskVolume, volTotal, volFree)
			}
		}
	})
}

func (r *Root) applyJunkCleanResult(attempted []string, report core.CleanReport) {
	attemptedSet := make(map[string]bool, len(attempted))
	for _, path := range attempted {
		attemptedSet[cleaner.Norm(path)] = true
	}
	hasInfo := map[string]bool{}
	keepTargets := map[string]bool{}
	for _, info := range report.FailInfo {
		norm := cleaner.Norm(info.Path)
		hasInfo[norm] = true
		if info.Reason != cleaner.FailInUse && info.Reason != cleaner.FailUnverified {
			keepTargets[norm] = true
		}
	}
	markMatchingTarget := func(failurePath string, onlyWithoutInfo bool) {
		if failurePath == "" {
			return
		}
		normFail := cleaner.Norm(failurePath)
		for targetNorm := range attemptedSet {
			if onlyWithoutInfo && hasInfo[targetNorm] {
				continue
			}
			if cleaner.AtOrUnder(normFail, targetNorm) {
				keepTargets[targetNorm] = true
			}
		}
	}
	for _, f := range append(append([]cleaner.CleanFailure{}, report.Manual...), report.SkippedItems...) {
		markMatchingTarget(f.Path, false)
	}
	if len(report.FailInfo) == 0 {
		for _, f := range report.Failed {
			markMatchingTarget(f.Path, true)
		}
	}
	liveByTarget := make(map[string]cleaner.RemainingLive, len(report.RemainingLive))
	for _, live := range report.RemainingLive {
		liveByTarget[cleaner.Norm(live.Path)] = live
	}
	for i := range r.junk.Categories {
		cat := &r.junk.Categories[i]
		kept := cat.Items[:0]
		for _, item := range cat.Items {
			norm := cleaner.Norm(item.Path)
			if attemptedSet[norm] {
				delete(r.junk.Selected, item.Path)
				// Targets that succeeded or left only active lock-file tails are
				// collapsed out of the current scan view; only real errors stay.
				if !keepTargets[norm] {
					continue
				}
				if live, ok := liveByTarget[norm]; ok {
					item.Size = live.Bytes
					item.FileCount = live.FileCount
				}
			}
			kept = append(kept, item)
		}
		cat.Items = kept
		var total uint64
		for _, item := range cat.Items {
			total += item.Size
		}
		cat.TotalSize = total
	}
}

func (r *Root) finishCleanup(action string, paths []string, report core.CleanReport, p *cleaner.CleanProgress) {
	snapshot := p.Snapshot()
	r.freed += snapshot.Bytes
	r.dashboard.Freed = core.FmtSize(r.freed)
	r.dashboard.FreedAny = r.freed > 0
	r.junk.FailedDetails = nil
	r.junk.ShowFailedDetails = false
	live := map[string]cleaner.RemainingLive{}
	for _, item := range report.RemainingLive {
		live[cleaner.Norm(item.Path)] = item
	}
	skippedTargets := 0
	for _, info := range report.FailInfo {
		if info.Reason == cleaner.FailInUse || info.Reason == cleaner.FailUnverified {
			skippedTargets++
			continue
		}
		r.junk.FailedDetails = append(r.junk.FailedDetails, r.junkFailedDetail(info, live[cleaner.Norm(info.Path)]))
	}
	for _, f := range report.Manual {
		r.junk.FailedDetails = append(r.junk.FailedDetails, view.JunkDetail{Text: f.Label(), Path: f.Path})
	}
	if len(report.FailInfo) == 0 {
		for _, f := range report.Failed {
			r.junk.FailedDetails = append(r.junk.FailedDetails, view.JunkDetail{Text: f.Label(), Path: f.Path})
		}
	}
	unresolved := len(report.Failed) + len(report.Manual) + len(report.SkippedItems)
	// Target summaries overlap for parent/child selections; classify each
	// original failure once, just as the CLI does.
	failed, skipped := p.SplitFailures(report.Failed)
	r.record(action, paths, report.OK, report.Skipped+uint(len(skipped)), uint(len(failed)+len(report.Manual)), snapshot.Bytes)
	if action == "clean" && !snapshot.Cancelled {
		deleted := snapshot.Files
		if deleted == 0 && report.OK > 0 {
			deleted = uint64(report.OK)
		}
		r.junk.CleanBanner = &view.JunkCleanBanner{
			FreedBytes:    snapshot.Bytes,
			DeletedFiles:  deleted,
			SkippedActive: skippedTargets > 0 || len(skipped) > 0,
		}
	}
	failedTargets := len(report.FailInfo) - skippedTargets
	switch {
	case unresolved > 0 && skippedTargets > 0 && failedTargets == 0 && len(report.Manual) == 0 && len(report.SkippedItems) == 0:
		r.dashboard.StatusText = r.tr(
			fmt.Sprintf("清理完成：已删除 %d 个文件，释放 %s（%d 个目标正在使用或无法确认，已跳过）", snapshot.Files, core.FmtSize(snapshot.Bytes), skippedTargets),
			fmt.Sprintf("Cleanup complete — %d files deleted, %s freed (%d target(s) in use; skipped)", snapshot.Files, core.FmtSize(snapshot.Bytes), skippedTargets),
		)
	case unresolved > 0:
		var zhParts, enParts []string
		if failedTargets > 0 {
			zhParts = append(zhParts, fmt.Sprintf("%d 个目标未能清理", failedTargets))
			enParts = append(enParts, fmt.Sprintf("%d target(s) could not be cleaned", failedTargets))
		}
		if manual := len(report.Manual); manual > 0 {
			zhParts = append(zhParts, fmt.Sprintf("%d 项需手动处理", manual))
			enParts = append(enParts, fmt.Sprintf("%d item(s) need manual action", manual))
		}
		if rule := len(report.SkippedItems); rule > 0 {
			zhParts = append(zhParts, fmt.Sprintf("%d 项按规则跳过", rule))
			enParts = append(enParts, fmt.Sprintf("%d item(s) skipped by rules", rule))
		}
		if skippedTargets > 0 {
			zhParts = append(zhParts, fmt.Sprintf("%d 个目标正在使用或无法确认，已跳过", skippedTargets))
			enParts = append(enParts, fmt.Sprintf("%d target(s) in use or unverified; skipped", skippedTargets))
		}
		if len(zhParts) == 0 {
			zhParts = append(zhParts, fmt.Sprintf("%d 项未能清理", unresolved))
			enParts = append(enParts, fmt.Sprintf("%d item(s) could not be cleaned", unresolved))
		}
		r.dashboard.StatusText = r.tr(
			fmt.Sprintf("部分清理完成：已删除 %d 个文件，释放 %s（%s）", snapshot.Files, core.FmtSize(snapshot.Bytes), strings.Join(zhParts, "；")),
			fmt.Sprintf("Cleanup partially complete — %d files deleted, %s freed (%s)", snapshot.Files, core.FmtSize(snapshot.Bytes), strings.Join(enParts, "; ")),
		)
	default:
		r.dashboard.StatusText = r.tr(
			fmt.Sprintf("清理完成：已删除 %d 个文件，释放 %s", snapshot.Files, core.FmtSize(snapshot.Bytes)),
			fmt.Sprintf("Cleanup complete — %d files deleted, %s freed", snapshot.Files, core.FmtSize(snapshot.Bytes)),
		)
	}
	if snapshot.Cancelled {
		r.dashboard.StatusText += " · " + r.tr("已取消，保留未完成目标", "Cancelled; unfinished targets retained")
	}
}

func (r *Root) junkFailedDetail(info cleaner.TargetFailInfo, remain cleaner.RemainingLive) view.JunkDetail {
	zhLabel := failReason(core.Chinese, info.Reason)
	enLabel := failReason(core.English, info.Reason)
	zhText := fmt.Sprintf("%s · %s（%d 个文件） · %s", zhLabel, core.FmtSize(remain.Bytes), remain.FileCount, info.Path)
	enText := fmt.Sprintf("%s · %s (%d files) · %s", enLabel, core.FmtSize(remain.Bytes), remain.FileCount, info.Path)
	return view.JunkDetail{Text: r.tr(zhText, enText), Path: info.Path}
}

func failReason(lang core.Language, reason cleaner.FailReason) string {
	zh := map[cleaner.FailReason]string{
		cleaner.FailInUse: "被占用", cleaner.FailAccessDenied: "权限不足", cleaner.FailUnverified: "占用状态未知", cleaner.FailChanged: "扫描后已变更",
		cleaner.FailWorktreeDirty: "保留：含未提交改动或未跟踪/忽略文件", cleaner.FailWorktreeLocked: "保留：worktree 已锁定",
		cleaner.FailWorktreeManaged: "保留：应用会话管理的 worktree，请在所属应用中清理", cleaner.FailWorktreeUnverified: "Git 登记或清理状态无法核验", cleaner.FailOther: "未能删除",
	}
	en := map[cleaner.FailReason]string{
		cleaner.FailInUse: "in use", cleaner.FailAccessDenied: "access denied", cleaner.FailUnverified: "in-use check inconclusive", cleaner.FailChanged: "changed since scan",
		cleaner.FailWorktreeDirty: "kept: uncommitted changes or untracked/ignored files", cleaner.FailWorktreeLocked: "kept: worktree is locked",
		cleaner.FailWorktreeManaged: "kept: application-managed worktree; remove through its app", cleaner.FailWorktreeUnverified: "Git registration or cleanup could not be verified", cleaner.FailOther: "not removed",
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
