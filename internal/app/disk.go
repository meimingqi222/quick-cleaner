package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func systemVolumeMount() string {
	if runtime.GOOS == "windows" {
		if drive := strings.TrimSpace(os.Getenv("SystemDrive")); len(drive) >= 1 {
			if c := drive[0]; (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				return diskindex.VolumeFromDriveLetter(c).MountPoint()
			}
		}
		return diskindex.VolumeFromDriveLetter('C').MountPoint()
	}
	return "/"
}

func isRootMount(mount string) bool {
	return mount == "/" || mount == `\`
}

func sameVolumeMount(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if isRootMount(a) || isRootMount(b) {
		return isRootMount(a) && isRootMount(b)
	}
	if da, okA := (diskindex.VolumeID{Mount: a}).DriveLetter(); okA {
		db, okB := (diskindex.VolumeID{Mount: b}).DriveLetter()
		return okB && da == db
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func primaryVolumeRow(rows []view.DiskPageVolume, systemMount string) (view.DiskPageVolume, bool) {
	if len(rows) == 0 {
		return view.DiskPageVolume{}, false
	}
	for _, row := range rows {
		if sameVolumeMount(row.ID.MountPoint(), systemMount) {
			return row, true
		}
	}
	return rows[0], true
}

func (r *Root) loadVolumes() {
	listVolumes, volumeSpace, sysMount := r.listVolumes, r.volumeSpace, r.systemMount
	go func() {
		volumes := listVolumes()
		rows := make([]view.DiskPageVolume, 0, len(volumes))
		for _, v := range volumes {
			row := view.DiskPageVolume{ID: v}
			if total, free, ok := volumeSpace(v); ok {
				row.Space = &view.DiskPageSpace{Total: total, Free: free}
			}
			rows = append(rows, row)
		}
		mount := sysMount()
		r.publish(func() {
			r.disk.Volumes = rows
			if primary, ok := primaryVolumeRow(rows, mount); ok {
				if r.disk.Volume.Mount == "" {
					r.disk.Volume = primary.ID
					r.disk.Space = primary.Space
				}
				if primary.Space != nil {
					r.status.DiskTotal = primary.Space.Total
					r.status.DiskFree = primary.Space.Free
					r.dashboard.DiskSize = core.FmtSize(primary.Space.Total)
				}
			}
			if r.active == view.Search && !r.busy() {
				r.scanSearch(false)
			}
		})
	}()
}

func (r *Root) scanDisk() {
	if r.busy() {
		return
	}
	v := r.disk.Volume
	if v.Mount == "" {
		r.message("没有可用的卷；请稍后重试。", "No volume available; retry after discovery.")
		return
	}
	if r.diskOwner == nil {
		owner, err := newDiskOwner(r.ctx)
		if err != nil {
			r.failure(err)
			return
		}
		r.attachDiskOwner(owner)
	}
	owner := r.diskOwner
	savedPath := r.disk.CurrentPath
	r.disk.Scanning = true
	r.search.Indexing = true
	r.disk.Error = ""
	r.message(fmt.Sprintf("正在深度分析磁盘 %s: 空间占用…", v.Display()), fmt.Sprintf("Analyzing space usage on %s:…", v.Display()))
	r.start(false, nil, func(ctx context.Context) func() {
		started := time.Now()
		var result *diskindex.ScanResult
		var err error
		if owner != nil {
			result, err = owner.Load(ctx, v)
		} else {
			result, err = scanNativeVolume(ctx, v)
		}
		if err == nil {
			err = ctx.Err()
		}
		elapsed := time.Since(started).Seconds()
		return func() {
			r.disk.Scanning = false
			r.search.Indexing = false
			if err != nil {
				if errors.Is(err, diskindex.ErrSourceUnavailable) {
					zh, en := diskSourceUnavailableCopy()
					r.disk.Error = r.tr(zh, en)
					r.message(fmt.Sprintf("磁盘分析失败：%s", zh), fmt.Sprintf("Disk analysis failed: %s", en))
					return
				}
				r.disk.Error = err.Error()
				r.message(fmt.Sprintf("磁盘分析失败：%s", err.Error()), fmt.Sprintf("Disk analysis failed: %s", err.Error()))
				return
			}
			if result == nil || result.Tree == nil {
				r.disk.Error = "Native index returned no tree"
				return
			}
			stale := result.Stale || result.Incomplete
			tree := r.preferMappedTree(v, result.Tree, stale)
			r.tree = tree
			r.treeStale = stale
			r.searchTrees[v.Mount] = tree
			r.searchTreeStale[v.Mount] = stale
			r.disk.Loaded = true
			r.disk.Stale = stale
			r.disk.UniqueSize = result.UniqueSize
			r.currentNode = r.tree.Root()
			if savedPath != "" && strings.HasPrefix(savedPath, v.Mount) {
				if ids := r.tree.FindPath(savedPath); len(ids) > 0 {
					r.currentNode = ids[len(ids)-1]
				}
			}
			r.diskSelected.Clear()
			// blocked subtrees are internal coverage metadata, never a
			// user-facing warning: transient gaps self-heal via retryableGaps,
			// system-protected dirs are expected and uncountable.
			r.rebuildDisk()
			r.search.Ready = true
			r.syncSearchStale()
			r.setSearchQuery(r.search.Query)
			core.ReleaseMemoryToOS()
			if result.Stale {
				r.message(
					fmt.Sprintf("%s 的索引可能已过期，请重新扫描以更新", v.Display()),
					fmt.Sprintf("The index for %s may be outdated. Rescan to update it.", v.Display()),
				)
			} else if result.Incomplete {
				r.message(
					fmt.Sprintf("%s 变更事件过多，当前索引尚未完全追平，再次扫描可继续更新", v.Display()),
					fmt.Sprintf("Too many pending changes on %s; index is only partially caught up—scan again to finish updating", v.Display()),
				)
			} else {
				r.message(
					fmt.Sprintf("磁盘分析完成：已索引 %d 个文件，占用 %s，耗时 %.1fs", result.FileCount, core.FmtSize(result.TotalSize), elapsed),
					fmt.Sprintf("Disk analysis complete — %d files indexed, %s used, took %.1fs", result.FileCount, core.FmtSize(result.TotalSize), elapsed),
				)
			}
		}
	})
}

func diskSourceUnavailableCopy() (string, string) {
	if runtime.GOOS == "windows" {
		return "需要管理员权限才能扫描此卷，请以管理员身份重新运行", "Administrator privileges are required to scan this volume; please relaunch as administrator"
	}
	return "磁盘索引源当前不可用，请检查权限后重试", "Disk index source is currently unavailable; check permissions and retry"
}

func searchSourceUnavailableCopy() (string, string) {
	if runtime.GOOS == "windows" {
		return "文件搜索需要管理员权限才能读取 $MFT，请以管理员身份重新运行", "File search requires administrator privileges to read $MFT. Please relaunch as administrator."
	}
	return "文件搜索需要更高权限或可用索引源才能建立索引", "File search requires administrator privileges or an available index source to build the index."
}

func (r *Root) attachDiskOwner(owner diskOwner) {
	r.diskOwner = owner
	if rb, ok := owner.(rebindableDiskOwner); ok {
		rb.SetRebindHook(func(vol diskindex.VolumeID, oldTree, newTree *diskindex.SizeTree) {
			r.publish(func() {
				r.swapReboundTree(vol, oldTree, newTree)
			})
		})
	}
}

// preferMappedTree adopts a freshly rebound zero-heap mapped tree if background
// persistence already finished before the UI callback arrived.
func (r *Root) preferMappedTree(vol diskindex.VolumeID, tree *diskindex.SizeTree, stale bool) *diskindex.SizeTree {
	if tree == nil || tree.IsMapped() {
		return tree
	}
	peek, ok := r.diskOwner.(peekDiskOwner)
	if !ok {
		return tree
	}
	latest := peek.Peek(vol)
	if latest == nil || !latest.Tree.IsMappedReplacementOf(tree) {
		return tree
	}
	if (latest.Stale || latest.Incomplete) != stale {
		return tree
	}
	return latest.Tree
}

// swapReboundTree replaces UI references to a heap-resident full-scan tree
// with its newly mapped v7 view so hundreds of MB of Go heap can be freed.
func (r *Root) swapReboundTree(_ diskindex.VolumeID, oldTree, newTree *diskindex.SizeTree) {
	if oldTree == nil || newTree == nil || oldTree == newTree {
		return
	}
	swapped := false
	if r.tree == oldTree {
		curPath := ""
		if oldTree.Valid(r.currentNode) {
			curPath = oldTree.PathOf(r.currentNode)
		}
		r.tree = newTree
		r.currentNode = newTree.Root()
		if curPath != "" {
			if idx, ok := newTree.FindNodeByPath(curPath); ok && newTree.IsDir(idx) {
				r.currentNode = idx
			}
		}
		r.rebuildDisk()
		swapped = true
	}
	for k, existing := range r.searchTrees {
		if existing == oldTree {
			r.searchTrees[k] = newTree
			swapped = true
		}
	}
	if swapped {
		core.ReleaseMemoryToOS()
	}
}

func (r *Root) syncSearchStale() {
	stale := false
	for mount := range r.searchTrees {
		if r.searchTreeStale[mount] {
			stale = true
			break
		}
	}
	if len(r.searchTrees) == 0 && r.tree != nil {
		stale = r.treeStale
	}
	r.search.Stale = stale
}

func (r *Root) rebuildDisk() {
	if r.tree == nil {
		return
	}
	t := r.tree
	if !t.Valid(r.currentNode) {
		r.currentNode = t.Root()
	}
	r.disk.CurrentName = t.NameOf(r.currentNode)
	r.disk.CurrentPath = t.PathOf(r.currentNode)
	r.disk.CurrentSize = t.SizeOf(r.currentNode)
	r.disk.AtRoot = r.currentNode == t.Root()
	r.disk.Crumbs = nil
	for id := r.currentNode; ; {
		r.disk.Crumbs = append([]view.DiskPageCrumb{{ID: id, Name: t.NameOf(id), Path: t.PathOf(id)}}, r.disk.Crumbs...)
		p, ok := t.ParentOf(id)
		if !ok || p == id {
			break
		}
		id = p
	}
	var nodes []diskindex.Node
	if r.disk.Tab == view.DiskFiles {
		nodes = t.LargestFiles(200)
	} else {
		nodes = t.Children(r.currentNode)
	}
	r.disk.Rows = make([]view.DiskPageRow, 0, len(nodes))
	for _, n := range nodes {
		path := t.PathOf(n.Idx)
		managed := cleaner.IsSystemManagedLocation(path)
		protected := managed || cleaner.IsProtected(path) || cleaner.IsWhitelisted(path) || cleaner.HasWhitelistEntryUnder(path)
		allowed := !protected && n.Idx != t.Root() && t.CoversSubtree(path)
		r.disk.Rows = append(r.disk.Rows, view.DiskPageRow{Node: n, Path: path, Protected: protected, CanSelect: allowed, CanDelete: allowed, CanEnter: n.IsDir})
	}
	r.refreshDiskSelection()
}

func (r *Root) diskActions() view.DiskPageActions {
	return view.DiskPageActions{StartScan: r.scanDisk, SwitchVolume: func(v diskindex.VolumeID) {
		if r.busy() {
			return
		}
		r.disk.Volume = v
		r.disk.Loaded = false
		r.disk.Stale = false
		r.tree = nil
		r.treeStale = false
		for _, row := range r.disk.Volumes {
			if row.ID == v {
				r.disk.Space = row.Space
			}
		}
		r.scanDisk()
	},
		Navigate: func(id uint32) {
			if r.tree != nil && r.tree.Valid(id) && r.tree.IsDir(id) {
				r.currentNode = id
				r.rebuildDisk()
			}
		}, Up: func() {
			if r.tree != nil {
				if p, ok := r.tree.ParentOf(r.currentNode); ok {
					r.currentNode = p
					r.rebuildDisk()
				}
			}
		}, SetTab: func(t view.DiskTab) { r.disk.Tab = t; r.rebuildDisk() }, SetCrumbsExpanded: func(on bool) { r.disk.CrumbsExpanded = on },
		ToggleSelected: func(row view.DiskPageRow) {
			if r.busy() || !row.CanSelect {
				return
			}
			r.diskSelected.Toggle(row.Path, row.Node.Size)
			r.refreshDiskSelection()
		}, SetViewSelected: func(on bool) {
			if r.busy() {
				return
			}
			paths := make([]string, 0, len(r.disk.Rows))
			sizes := make([]uint64, 0, len(r.disk.Rows))
			for _, row := range r.disk.Rows {
				if row.CanSelect {
					paths = append(paths, row.Path)
					sizes = append(sizes, row.Node.Size)
				}
			}
			r.diskSelected.SetMany(paths, sizes, on)
			r.refreshDiskSelection()
		}, ClearSelection: func() {
			if !r.busy() {
				r.diskSelected.Clear()
				r.refreshDiskSelection()
			}
		},
		RequestDelete: func(row view.DiskPageRow) {
			if row.CanDelete {
				r.requestDiskPathDelete(row)
			}
		}, RequestDeleteSelected: r.requestSelectedDiskDelete,
		SetRecycleBin: func(on bool) {
			if !r.busy() {
				r.settings.DeleteToRecycleBin = on
				r.disk.ToRecycleBin = on
				r.save(r.settings)
				r.installMenu()
			}
		}, CopyPath: r.copy,
	}
}

func declutterNoun(tab view.DeclutterTab) (string, string) {
	switch tab {
	case view.DeclutterDownloads:
		return "下载项", "downloads"
	case view.DeclutterLargeFiles:
		return "大文件", "large files"
	case view.DeclutterSimilarPhotos:
		return "相似照片", "similar photos"
	case view.DeclutterDuplicates:
		return "重复文件", "duplicate files"
	default:
		return "项目", "items"
	}
}

func (r *Root) requestDiskPathDelete(row view.DiskPageRow) {
	if r.busy() || !row.CanDelete {
		return
	}
	if cleaner.IsProtected(row.Path) {
		r.message(fmt.Sprintf("「%s」是受保护的系统路径，不能删除", row.Path), fmt.Sprintf("\"%s\" is a protected system path and cannot be deleted", row.Path))
		return
	}
	scope := r.tr("文件", "File")
	if row.Node.IsDir {
		scope = r.tr("整个目录及其内容", "Folder and all its contents")
	}
	body := fmt.Sprintf("%s: %s (%s)", scope, row.Path, core.FmtSize(row.Node.Size))
	r.askDiskDisposal(r.settings.DeleteToRecycleBin, body, "", func() {
		r.requestDiskDelete([]string{row.Path})
	})
}

func (r *Root) askDiskDisposal(recycle bool, body, scope string, accept func()) {
	kind, title := view.ConfirmDelete, r.tr("确认永久删除", "Confirm permanent deletion")
	method := disposalDetail(r, recycle)
	if recycle {
		kind, title = view.ConfirmRecycle, r.tr("确认移入回收站", "Confirm move to Recycle Bin")
		method += r.tr("清空回收站后才会释放空间。", " Space is not reclaimed until the Recycle Bin is emptied.")
	}
	caution := r.tr("请确认它不是正在使用的程序或数据；被占用或受保护的条目会跳过并如实报告。", "Make sure this is not data of a program that is currently running; protected or in-use items are skipped and reported.")
	r.askKind(kind, title, body+"\n\n"+method+"\n"+caution+scope, accept)
}

// requestSelectedDiskDelete resolves exclusions into removable paths off the UI
// thread: a directory being split around an excluded child is walked recursively,
// which on a large folder froze the window before the confirmation appeared.
func (r *Root) requestSelectedDiskDelete() {
	if r.busy() || r.diskSelected.IsEmpty() {
		return
	}
	r.start(false, nil, func(ctx context.Context) func() {
		paths := r.diskSelected.ResolveTargets()
		targets, gone, failed := captureDiskTargets(ctx, paths)
		return func() { r.requestDiskTargets(paths, targets, gone, failed) }
	})
}

// captureDiskTargets freezes the identity of every path still on disk. A path
// confirmed missing has nothing to delete and is returned in gone; the index
// lags the disk, so a select-all in a churning folder like Temp always has a
// few. A path that exists but cannot be frozen is returned in failed: unknown
// identity refuses the whole batch, it is never skipped like a missing path.
func captureDiskTargets(ctx context.Context, paths []string) (targets []core.ArbitraryTarget, gone []string, failed string) {
	return captureDiskTargetsUsing(ctx, paths, core.CaptureArbitraryTarget)
}

func captureDiskTargetsUsing(ctx context.Context, paths []string, capture func(string) core.ArbitraryTarget) (targets []core.ArbitraryTarget, gone []string, failed string) {
	for _, path := range paths {
		if ctx.Err() != nil {
			return nil, nil, path
		}
		target := capture(path)
		if target.Identity != nil {
			targets = append(targets, target)
			continue
		}
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			gone = append(gone, path)
			continue
		}
		return nil, nil, path
	}
	return targets, gone, ""
}

func (r *Root) requestDiskDelete(paths []string) {
	targets, gone, failed := captureDiskTargets(context.Background(), paths)
	r.requestDiskTargets(paths, targets, gone, failed)
}

func (r *Root) requestDiskTargets(paths []string, targets []core.ArbitraryTarget, gone []string, failed string) {
	if r.job != nil || r.tree == nil || !r.disk.Loaded {
		return
	}
	if failed != "" {
		r.message(fmt.Sprintf("无法冻结目标身份（%s）；未删除。", failed), fmt.Sprintf("Target identity could not be frozen (%s); nothing was deleted.", failed))
		return
	}
	// Size only what will be deleted: the selection total also counts rows
	// already gone from disk.
	var size uint64
	for _, target := range targets {
		path := target.Path
		id, ok := r.tree.FindNodeByPath(path)
		if !ok || id == r.tree.Root() || !r.tree.CoversSubtree(path) || cleaner.IsProtected(path) || cleaner.IsWhitelisted(path) || cleaner.HasWhitelistEntryUnder(path) {
			r.message("所选路径受保护或索引覆盖未知；未删除。", "Selected path is protected or index coverage is unknown; nothing was deleted.")
			return
		}
		size += r.tree.SizeOf(id)
	}
	if len(targets) == 0 {
		if len(gone) > 0 {
			r.pruneDiskPaths(gone, diskindex.PruneProofUnknown)
			r.message(fmt.Sprintf("所选 %d 项已不在磁盘上，已从列表移除。", len(gone)), fmt.Sprintf("%d selected items are no longer on disk and were removed from the list.", len(gone)))
		}
		return
	}
	proof := diskDeletePruneProof(r.tree, targets)
	r.requestArbitraryClean("disk", targets, size, "", func(core.CleanReport) { r.pruneDiskPaths(paths, proof) })
}

// pruneDiskPaths removes the deleted paths from the in-memory index instead
// of rescanning the volume: ancestors lose their sizes, the search index
// (the same tree) stays consistent, and the position keeps the deepest
// surviving ancestor—matching the Rust reference's prune_deleted_from_mft.
// Which paths are really gone is checked on a worker: a select-all delete in
// a large folder costs one stat per row.
//
// The file-search goroutine walks this same tree. Cancelling it only signals,
// so the worker waits for it to exit, and new searches are held until the
// edit is applied; otherwise reader and writer race on the tree slots.
// Free space is re-read from the system: a path that left for the Trash still
// occupies the volume, so pruned sizes say nothing about free space.
func (r *Root) pruneDiskPaths(paths []string, proof diskindex.PruneProof) {
	if r.tree == nil || len(paths) == 0 {
		return
	}
	orig := r.tree
	origStale := r.treeStaleFor(orig)
	owner := r.diskOwner
	reader := r.holdSearch()
	volume, space := r.disk.Volume, r.volumeSpace
	// A mutation job: even when cancelled its finish runs, so the confirmed
	// part is applied and searches are released.
	started := r.start(true, nil, func(ctx context.Context) func() {
		if reader != nil {
			<-reader
		}
		gone := make([]string, 0, len(paths))
		for _, path := range paths {
			if ctx.Err() != nil {
				break
			}
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				gone = append(gone, path)
			}
		}
		// Prune inside DiskIndex's volume gate when available so stale UI
		// snapshots never overwrite a newer background-replayed tree/watermark.
		replacement := pruneOwnerOrClone(ctx, owner, orig, origStale, gone, proof)
		total, free, ok := space(volume)
		return func() {
			if replacement != nil && r.tree == orig {
				path := orig.PathOf(r.currentNode)
				r.replacePrunedTree(orig, replacement)
				r.restoreCurrentDirectory(path)
				r.diskSelected.Clear()
				r.rebuildDisk()
			} else if replacement != nil {
				r.applyDiskPrune(gone, proof)
			} else {
				r.diskSelected.Clear()
				r.rebuildDisk()
			}
			if ok {
				r.setVolumeSpace(volume, total, free)
			}
			r.releaseSearch()
		}
	})
	if !started {
		r.releaseSearch()
	}
}

// holdSearch stops the running search and keeps new ones from starting until
// releaseSearch. It returns a channel closed when the stopped search exits.
func (r *Root) holdSearch() <-chan struct{} {
	reader := r.searchDone
	r.searchSlot.Cancel()
	r.searchDone = nil
	r.searchHeld = true
	return reader
}

func (r *Root) releaseSearch() {
	r.searchHeld = false
	if r.search.Query != "" {
		r.setSearchQuery(r.search.Query)
	} else {
		r.search.Searching = false
	}
}

func (r *Root) setVolumeSpace(volume diskindex.VolumeID, total, free uint64) {
	space := &view.DiskPageSpace{Total: total, Free: free}
	for i := range r.disk.Volumes {
		if r.disk.Volumes[i].ID == volume {
			r.disk.Volumes[i].Space = space
		}
	}
	if r.disk.Volume == volume {
		r.disk.Space = space
	}
	if primary, ok := primaryVolumeRow(r.disk.Volumes, r.systemMount()); ok && primary.ID == volume {
		r.status.DiskTotal = total
		r.status.DiskFree = free
		r.dashboard.DiskSize = core.FmtSize(total)
	}
}

// applyDiskPrune removes paths already confirmed gone from disk. Callers go
// through pruneDiskPaths, which has already stopped every tree reader.
func (r *Root) applyDiskPrune(gone []string, proof diskindex.PruneProof) {
	orig := r.tree
	if orig == nil {
		return
	}
	// Slot IDs can change when pruning adopts a newer index snapshot.
	path := orig.PathOf(r.currentNode)
	r.pruneLoadedTrees(gone, proof)
	r.restoreCurrentDirectory(path)
	r.diskSelected.Clear()
	r.rebuildDisk()
}

func (r *Root) restoreCurrentDirectory(path string) {
	if r.tree == nil {
		return
	}
	r.currentNode = r.tree.Root()
	for _, id := range r.tree.FindPath(path) {
		if !r.tree.IsDir(id) {
			break
		}
		r.currentNode = id
	}
}

func rememberPrunedScan(ctx context.Context, owner diskOwner, scan *diskindex.ScanResult) {
	if owner == nil || scan == nil || scan.Tree == nil {
		return
	}
	rem, ok := owner.(rememberDiskOwner)
	if !ok {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Keep Remember bounded so an active background refresh cannot stall completion.
	bounded, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_ = rem.Remember(bounded, scan)
}

func (r *Root) treeStaleFor(orig *diskindex.SizeTree) bool {
	if orig == nil {
		return false
	}
	if r.tree == orig && r.treeStale {
		return true
	}
	mount := normMount(orig.Volume().MountPoint())
	for k, existing := range r.searchTrees {
		if existing == orig && r.searchTreeStale[k] {
			return true
		}
		if mount != "" && normMount(k) == mount && r.searchTreeStale[k] {
			return true
		}
	}
	return false
}

func pruneOwnerOrClone(ctx context.Context, owner diskOwner, orig *diskindex.SizeTree, origStale bool, gone []string, proof diskindex.PruneProof) *diskindex.ScanResult {
	if orig == nil || len(gone) == 0 {
		return nil
	}
	if po, hasPruner := owner.(pruneDiskOwner); hasPruner {
		if res := pruneOwnerPaths(ctx, po, orig.Volume(), gone, proof); res != nil {
			if res.Tree != orig || (res.Stale || res.Incomplete) != origStale {
				return res
			}
			return nil
		}
		// A busy owner may already have a newer snapshot. Only edit the UI copy.
		return pruneLocalSnapshot(ctx, nil, orig, origStale, gone, proof)
	}
	return pruneLocalSnapshot(ctx, owner, orig, origStale, gone, proof)
}

func pruneOwnerPaths(ctx context.Context, owner pruneDiskOwner, volume diskindex.VolumeID, gone []string, proof diskindex.PruneProof) *diskindex.ScanResult {
	if ctx == nil {
		ctx = context.Background()
	}
	bounded, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	res, _, err := owner.PrunePaths(bounded, volume, gone, proof)
	if err != nil || res == nil || res.Tree == nil {
		return nil
	}
	return res
}

func pruneLocalSnapshot(ctx context.Context, owner diskOwner, orig *diskindex.SizeTree, stale bool, gone []string, proof diskindex.PruneProof) *diskindex.ScanResult {
	scan := &diskindex.ScanResult{Volume: orig.Volume(), Tree: orig, Stale: stale}
	updated, needsRebuild := scan.PruneGonePaths(gone, proof)
	if updated == scan {
		return nil
	}
	if !needsRebuild {
		rememberPrunedScan(ctx, owner, updated)
	}
	return updated
}

func (r *Root) replacePrunedTree(orig *diskindex.SizeTree, updated *diskindex.ScanResult) (diskChanged, anyChanged bool) {
	if orig == nil || updated == nil || updated.Tree == nil {
		return false, false
	}
	clone, stale := updated.Tree, updated.Stale || updated.Incomplete
	if r.tree == orig {
		r.tree = clone
		r.treeStale = stale
		r.disk.Stale = stale
		r.disk.UniqueSize = updated.UniqueSize
		diskChanged = true
		anyChanged = true
	}
	if r.searchTrees != nil {
		replaced := false
		for k, existing := range r.searchTrees {
			if existing == orig {
				r.searchTrees[k] = clone
				if r.searchTreeStale != nil {
					r.searchTreeStale[k] = stale
				}
				replaced = true
				anyChanged = true
			}
		}
		if !replaced && diskChanged {
			if mount := clone.Volume().MountPoint(); mount != "" {
				if _, exists := r.searchTrees[mount]; !exists {
					r.searchTrees[mount] = clone
					if r.searchTreeStale != nil {
						r.searchTreeStale[mount] = r.treeStale
					}
					anyChanged = true
				}
			}
		}
	}
	if anyChanged {
		r.syncSearchStale()
	}
	return diskChanged, anyChanged
}

// pruneLoadedTrees prunes every loaded tree (r.tree and r.searchTrees) that
// matches any path in gone, preferring DiskIndex.PrunePaths so newer
// background-replayed snapshots and watermarks are never overwritten.
func (r *Root) pruneLoadedTrees(gone []string, proof diskindex.PruneProof) bool {
	if len(gone) == 0 {
		return false
	}
	snapshots := r.snapshotLoadedTrees()
	pruned := pruneSnapshotSet(r.ctx, nil, r.diskOwner, snapshots, gone, proof)
	diskTreeChanged := false
	for orig, rep := range pruned {
		if dc, _ := r.replacePrunedTree(orig, rep); dc {
			diskTreeChanged = true
		}
	}
	return diskTreeChanged
}

func pruneSnapshotSet(
	ctx context.Context,
	cancelled func() bool,
	owner diskOwner,
	snapshots []loadedTreeSnapshot,
	gone []string,
	proof diskindex.PruneProof,
) map[*diskindex.SizeTree]*diskindex.ScanResult {
	if len(gone) == 0 || len(snapshots) == 0 {
		return nil
	}
	perVolume := make(map[string]*diskindex.ScanResult)
	pruned := make(map[*diskindex.SizeTree]*diskindex.ScanResult)
	for _, snap := range snapshots {
		if ctx != nil && ctx.Err() != nil || (cancelled != nil && cancelled()) {
			break
		}
		if po, ok := owner.(pruneDiskOwner); ok {
			mountKey := normMount(snap.orig.Volume().MountPoint())
			result, seen := perVolume[mountKey]
			if !seen {
				result = pruneOwnerPaths(ctx, po, snap.orig.Volume(), gone, proof)
				perVolume[mountKey] = result
			}
			if result != nil {
				if result.Tree != snap.orig || (result.Stale || result.Incomplete) != snap.stale {
					pruned[snap.orig] = result
				}
				continue
			}
			if local := pruneLocalSnapshot(ctx, nil, snap.orig, snap.stale, gone, proof); local != nil {
				pruned[snap.orig] = local
			}
			continue
		}
		if local := pruneLocalSnapshot(ctx, owner, snap.orig, snap.stale, gone, proof); local != nil {
			pruned[snap.orig] = local
		}
	}
	if len(pruned) == 0 {
		return nil
	}
	return pruned
}

type loadedTreeSnapshot struct {
	orig  *diskindex.SizeTree
	stale bool
}

// snapshotLoadedTrees captures deduplicated immutable tree pointers and their
// effective stale flags on the UI thread so workers never read Root maps.
func (r *Root) snapshotLoadedTrees() []loadedTreeSnapshot {
	seen := make(map[*diskindex.SizeTree]bool)
	var out []loadedTreeSnapshot
	add := func(t *diskindex.SizeTree) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, loadedTreeSnapshot{orig: t, stale: r.treeStaleFor(t)})
	}
	add(r.tree)
	for _, t := range r.searchTrees {
		add(t)
	}
	return out
}

// maxCleanedContentChildStats bounds direct-child os.Stat probes for OpContents
// cache directories during post-clean index pruning so huge directories cannot
// delay cleanup completion.
var maxCleanedContentChildStats = 4096

// pruneSnapshotsForCleanedTargets runs entirely on a worker goroutine: it stats
// cleaned filesystem targets (and bounded indexed children for OpContents) and
// prunes affected snapshots via DiskIndex.PrunePaths (or local clone fallback).
func pruneSnapshotsForCleanedTargets(
	ctx context.Context,
	cancelled func() bool,
	owner diskOwner,
	targets []core.CleanTarget,
	snapshots []loadedTreeSnapshot,
) map[*diskindex.SizeTree]*diskindex.ScanResult {
	if len(targets) == 0 || len(snapshots) == 0 {
		return nil
	}
	gone := collectGoneCleanedPaths(ctx, cancelled, targets, snapshots)
	if len(gone) == 0 {
		return nil
	}
	return pruneSnapshotSet(ctx, cancelled, owner, snapshots, gone, diskindex.PruneProofUnknown)
}

func (r *Root) applyPrunedTreeMap(pruned map[*diskindex.SizeTree]*diskindex.ScanResult) {
	if len(pruned) == 0 {
		return
	}
	var path string
	if r.tree != nil {
		path = r.tree.PathOf(r.currentNode)
	}
	diskChanged, anyChanged := false, false
	for orig, rep := range pruned {
		dc, ac := r.replacePrunedTree(orig, rep)
		diskChanged = diskChanged || dc
		anyChanged = anyChanged || ac
	}
	if diskChanged && r.tree != nil {
		r.restoreCurrentDirectory(path)
		r.diskSelected.Clear()
		r.rebuildDisk()
	}
	if anyChanged && r.search.Query != "" {
		r.setSearchQuery(r.search.Query)
	}
}

func collectGoneCleanedPaths(ctx context.Context, cancelled func() bool, targets []core.CleanTarget, snapshots []loadedTreeSnapshot) []string {
	var gone []string
	seenGone := make(map[string]bool)
	addGone := func(path string) {
		key := cleaner.Norm(path)
		if key == "" || seenGone[key] {
			return
		}
		seenGone[key] = true
		gone = append(gone, path)
	}
	stopped := func() bool {
		return ctx.Err() != nil || (cancelled != nil && cancelled())
	}
	childProbes := 0
	for _, target := range targets {
		if stopped() {
			break
		}
		if target.Path == "" || core.IsVirtualPath(target.Path) {
			continue
		}
		_, err := os.Lstat(target.Path)
		if os.IsNotExist(err) {
			addGone(target.Path)
			continue
		}
		if err != nil || target.Operation.Kind != core.OpContents || childProbes >= maxCleanedContentChildStats {
			continue
		}
		// OpContents deletes the directory's children while keeping the shell
		// directory itself; check bounded indexed direct children so deleted
		// cache files leave Disk Lens & Search immediately without stalling.
		for _, snap := range snapshots {
			if stopped() || childProbes >= maxCleanedContentChildStats {
				break
			}
			idx, ok := snap.orig.FindNodeByPath(target.Path)
			if !ok {
				continue
			}
			for _, child := range snap.orig.ChildIndices(idx) {
				if stopped() || childProbes >= maxCleanedContentChildStats {
					break
				}
				childPath := snap.orig.PathOf(child)
				if childPath == "" {
					continue
				}
				childProbes++
				if _, err := os.Lstat(childPath); os.IsNotExist(err) {
					addGone(childPath)
				}
			}
		}
	}
	return gone
}

func (r *Root) diskRecycleResult(report core.CleanReport, cancelled bool) {
	zh := fmt.Sprintf("已移入回收站 %d 项", report.OK)
	en := fmt.Sprintf("Moved %d item(s) to the Recycle Bin", report.OK)
	if report.Skipped > 0 {
		zh += fmt.Sprintf("；跳过 %d 项", report.Skipped)
		en += fmt.Sprintf("; %d skipped", report.Skipped)
	}
	if failed := len(report.Failed) + len(report.Manual); failed > 0 {
		zh += fmt.Sprintf("；%d 项未能移入，请检查占用情况和访问权限", failed)
		en += fmt.Sprintf("; %d failed. Check for files in use and access permissions", failed)
	}
	if cancelled {
		zh, en = "已取消；"+zh, "Cancelled; "+en
	}
	r.message(zh, en)
}

func (r *Root) requestArbitraryClean(action string, targets []core.ArbitraryTarget, size uint64, warning string, finish func(core.CleanReport)) {
	if len(targets) == 0 || r.job != nil {
		return
	}
	// Declutter always promises Trash ("restorable"), as the Rust reference
	// did; only the disk lens follows the delete-to-recycle-bin setting.
	disposal := cleaner.Permanent
	if r.settings.DeleteToRecycleBin || action == "declutter" {
		disposal = cleaner.RecycleBin
	}
	paths := make([]string, len(targets))
	for i, t := range targets {
		paths[i] = t.Path
	}
	accept := func() {
		p := cleaner.NewCleanProgress(0, 0)
		r.dashboard.Recycling = disposal == cleaner.RecycleBin
		if action == "disk" {
			r.disk.Cleaning = true
			if disposal == cleaner.RecycleBin {
				r.message(fmt.Sprintf("正在把 %d 项移入回收站…", len(paths)), fmt.Sprintf("Moving %d item(s) to the Recycle Bin…", len(paths)))
			} else if len(paths) == 1 {
				r.message(fmt.Sprintf("正在删除 %s…", paths[0]), fmt.Sprintf("Deleting %s…", paths[0]))
			} else {
				r.message(fmt.Sprintf("正在批量删除 %d 项…", len(paths)), fmt.Sprintf("Deleting %d selected items…", len(paths)))
			}
		}
		if action == "declutter" {
			r.declutter.Cleaning = true
			r.message(fmt.Sprintf("正在把 %d 项移入废纸篓...", len(paths)), fmt.Sprintf("Moving %d items to Trash...", len(paths)))
		}
		r.start(true, p, func(context.Context) func() {
			report := r.cleanArbitrary(targets, disposal, p)
			return func() {
				r.dashboard.Recycling = false
				r.disk.Cleaning = false
				r.declutter.Cleaning = false
				r.finishCleanup(action, paths, report, p)
				if action == "disk" && disposal == cleaner.RecycleBin {
					r.diskRecycleResult(report, p.Cancelled())
				} else if action == "disk" && len(paths) == 1 && !p.Cancelled() {
					if len(report.Failed)+len(report.Manual) > 0 {
						r.message(fmt.Sprintf("删除失败：%s（被占用或权限不足）", paths[0]), fmt.Sprintf("Failed to delete %s (in use or access denied)", paths[0]))
					} else if report.Skipped > 0 {
						r.message(fmt.Sprintf("「%s」是受保护的系统路径，不能删除", paths[0]), fmt.Sprintf("\"%s\" is a protected system path and cannot be deleted", paths[0]))
					} else {
						snap := p.Snapshot()
						r.message(fmt.Sprintf("已删除 %s（%d 个文件，%s）", paths[0], snap.Files, core.FmtSize(snap.Bytes)), fmt.Sprintf("Deleted %s (%d files, %s)", paths[0], snap.Files, core.FmtSize(snap.Bytes)))
					}
				} else if action == "disk" && !p.Cancelled() {
					snap := p.Snapshot()
					skipped := len(report.Failed) + len(report.Manual) + len(report.SkippedItems)
					if skipped == 0 {
						r.message(fmt.Sprintf("批量删除完成：已删除 %d 个文件，释放 %s", snap.Files, core.FmtSize(snap.Bytes)), fmt.Sprintf("Batch delete complete — %d files deleted, %s freed", snap.Files, core.FmtSize(snap.Bytes)))
					} else {
						r.message(fmt.Sprintf("批量删除完成，释放 %s（%d 项受保护或被占用已跳过）", core.FmtSize(snap.Bytes), skipped), fmt.Sprintf("Batch delete complete, freed %s (%d skipped — protected or in use)", core.FmtSize(snap.Bytes), skipped))
					}
				} else if action == "declutter" && !p.Cancelled() {
					failed := len(report.Failed) + len(report.Manual)
					nounZh, nounEn := declutterNoun(r.declutter.Tab)
					if failed == 0 {
						r.message(fmt.Sprintf("已把 %d 个%s移入废纸篓", report.OK, nounZh), fmt.Sprintf("Moved %d %s to Trash", report.OK, nounEn))
					} else {
						r.message(fmt.Sprintf("已把 %d 个%s移入废纸篓；%d 个失败", report.OK, nounZh, failed), fmt.Sprintf("Moved %d %s to Trash; %d failed", report.OK, nounEn, failed))
					}
				}
				if p.Cancelled() {
					r.disk.Loaded = false
					r.declutter.Scanned = false
					return
				}
				finish(report)
			}
		})
	}
	if warning != "" {
		warning += "\n\n"
	}
	if action == "declutter" {
		detail := r.tr(fmt.Sprintf("将把 %d 项移入废纸篓。", len(targets)), fmt.Sprintf("%d items will be moved to the Trash.", len(targets))) + "\n\n" + r.tr("移入废纸篓不释放磁盘空间；需要真正释放时再清空废纸篓。移走的条目可从废纸篓恢复。", "Moving to the Trash does not free disk space; empty the Trash to reclaim it. Moved items can be restored from the Trash.") + confirmScope(r, paths)
		r.askKind(view.ConfirmRecycle, r.tr("确认移入废纸篓", "Confirm move to Trash"), warning+detail, accept)
	} else {
		body := r.tr(fmt.Sprintf("将永久删除 %d 项，释放约 %s 磁盘空间。", len(targets), core.FmtSize(size)), fmt.Sprintf("%d items will be permanently deleted, freeing about %s.", len(targets), core.FmtSize(size)))
		if disposal == cleaner.RecycleBin {
			body = r.tr(fmt.Sprintf("将把 %d 项（%s）移入回收站。", len(targets), core.FmtSize(size)), fmt.Sprintf("Move %d item(s) (%s) to the Recycle Bin.", len(targets), core.FmtSize(size)))
		}
		r.askDiskDisposal(disposal == cleaner.RecycleBin, warning+body, confirmScope(r, paths), accept)
	}
	for _, path := range paths {
		if cleaner.UnderHomeAppSupport(path) {
			r.confirmation.AppData = true
		}
	}
}

func (r *Root) setSearchQuery(q string) {
	r.search.Query = q
	if r.searchHeld {
		// A prune is editing the tree; releaseSearch reruns this query.
		r.searchSlot.Cancel()
		r.search.Searching = q != ""
		return
	}
	trees := make([]*diskindex.SizeTree, 0, len(r.searchTrees))
	keys := make([]string, 0, len(r.searchTrees))
	for key := range r.searchTrees {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		trees = append(trees, r.searchTrees[key])
	}
	if len(trees) == 0 && r.tree != nil {
		trees = append(trees, r.tree)
	}
	r.search.Results = nil
	r.search.Searching = len(trees) != 0 && q != ""
	if len(trees) == 0 || q == "" {
		r.searchSlot.Cancel()
		return
	}
	ctx, gen := r.searchSlot.Begin(r.ctx)
	// Cancelling the previous search does not stop it at once. Its done channel
	// is chained into this one, so searchDone closing means every earlier
	// reader has left the tree too; pruneDiskPaths waits on that alone.
	previous := r.searchDone
	done := make(chan struct{})
	r.searchDone = done
	go func() {
		defer func() {
			if previous != nil {
				<-previous
			}
			close(done)
		}()
		timer := time.NewTimer(120 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		var hits []diskindex.SearchHit
		for _, tree := range trees {
			hits = append(hits, tree.SearchCancellable(ctx, q, 500-len(hits))...)
			if len(hits) >= 500 || ctx.Err() != nil {
				break
			}
		}
		if ctx.Err() != nil {
			return
		}
		r.publish(func() {
			if !r.searchSlot.IsCurrent(gen) {
				return
			}
			r.search.Results = hits
			r.search.Searching = false
			r.sortSearch()
		})
	}()
}

// Search owns all indexed volumes, not the currently displayed disk tab.
// Entering the menu only fills volumes that have no index yet; force (the
// Scan button) revisits the shared owner to replay changes.
func (r *Root) scanSearch(force bool) {
	if r.busy() {
		return
	}
	if r.diskOwner == nil {
		owner, err := newDiskOwner(r.ctx)
		if err != nil {
			r.failure(err)
			return
		}
		r.attachDiskOwner(owner)
	}
	owner := r.diskOwner
	// Without a shared disk owner, unelevated Windows cannot read $MFT or
	// consult a persisted cache. An existing index stays searchable; with none,
	// explain why instead of reporting a failed scan.
	if owner == nil && runtime.GOOS == "windows" && !platform.IsElevated() {
		if len(r.searchTrees) == 0 {
			zh, en := searchSourceUnavailableCopy()
			r.message(zh, en)
			return
		}
		r.search.Ready = true
		r.syncSearchStale()
		r.message("搜索索引就绪", "Search index ready")
		r.setSearchQuery(r.search.Query)
		return
	}
	var volumes []diskindex.VolumeID
	for _, row := range r.disk.Volumes {
		if r.searchTrees[row.ID.Mount] == nil || (force && owner != nil) {
			volumes = append(volumes, row.ID)
		}
	}
	if len(volumes) == 0 {
		r.search.Ready = len(r.searchTrees) > 0
		r.syncSearchStale()
		r.setSearchQuery(r.search.Query)
		return
	}
	r.search.Indexing = true
	r.start(false, nil, func(ctx context.Context) func() {
		loaded := map[string]*diskindex.SizeTree{}
		loadedStale := map[string]bool{}
		var failures []string
		unavailableCount := 0
		for _, volume := range volumes {
			if ctx.Err() != nil {
				break
			}
			var scan *diskindex.ScanResult
			var err error
			if owner != nil {
				scan, err = owner.Load(ctx, volume)
			} else {
				scan, err = scanNativeVolume(ctx, volume)
			}
			if err != nil {
				if errors.Is(err, diskindex.ErrSourceUnavailable) {
					unavailableCount++
				} else {
					failures = append(failures, volume.Mount+": "+err.Error())
				}
				continue
			}
			if scan == nil || scan.Tree == nil {
				failures = append(failures, volume.Mount+": native index returned no tree")
				continue
			}
			loaded[volume.Mount] = scan.Tree
			loadedStale[volume.Mount] = scan.Stale || scan.Incomplete
		}
		return func() {
			r.search.Indexing = false
			for mount, tree := range loaded {
				r.searchTrees[mount] = r.preferMappedTree(tree.Volume(), tree, loadedStale[mount])
				r.searchTreeStale[mount] = loadedStale[mount]
			}
			r.search.Ready = len(r.searchTrees) > 0
			r.syncSearchStale()
			core.ReleaseMemoryToOS()
			switch {
			case len(failures) != 0:
				r.failure(fmt.Errorf("incomplete search index: %s", strings.Join(failures, "; ")))
			case unavailableCount > 0 && len(r.searchTrees) == 0:
				zh, en := searchSourceUnavailableCopy()
				r.message(zh, en)
			case r.search.Ready && r.search.Stale:
				r.message(
					"部分搜索索引可能已过期，请重新扫描以更新",
					"Some search indexes may be outdated. Rescan to update them.",
				)
			}
			r.setSearchQuery(r.search.Query)
		}
	})
}
func (r *Root) sortSearch() {
	view.SortSearchResults(r.search.Results, r.search.GroupByKind, r.search.SortColumn, r.search.Ascending)
}
func (r *Root) searchActions() view.SearchPageActions {
	return view.SearchPageActions{SetQuery: r.setSearchQuery, ToggleGroupByKind: func() { r.search.GroupByKind = !r.search.GroupByKind; r.sortSearch() }, SortBy: func(c view.SearchSortColumn) {
		if c == r.search.SortColumn {
			r.search.Ascending = !r.search.Ascending
		} else {
			r.search.SortColumn = c
			r.search.Ascending = c != view.SearchSortSize
		}
		r.sortSearch()
	}, Open: r.open, Reveal: r.reveal}
}

// refreshDiskSelection updates only the selection state of the current rows.
// A checkbox click cannot change a row's protection, whitelist or coverage, so
// it must not re-run those per-row checks (about 50 ms on a 7400-entry folder).
// Rows of one folder share a parent: its state is resolved once and each row
// checks only its own entry.
func (r *Root) refreshDiskSelection() {
	parent, parentSelected := "", false
	if r.tree != nil && r.disk.Tab != view.DiskFiles {
		parent = filepath.Clean(r.disk.CurrentPath)
		parentSelected = r.diskSelected.IsSelected(parent)
	}
	r.disk.SelectedCount = r.diskSelected.Len()
	r.disk.SelectedSize = r.diskSelected.TotalSize()
	picked, selectable := 0, 0
	for i := range r.disk.Rows {
		row := &r.disk.Rows[i]
		if parent != "" && filepath.Dir(row.Path) == parent {
			row.Selected = r.diskSelected.ChildSelected(row.Path, parentSelected)
		} else {
			row.Selected = r.diskSelected.IsSelected(row.Path)
		}
		if row.CanSelect {
			selectable++
			if row.Selected {
				picked++
			}
		}
	}
	r.disk.CanSelectView = selectable > 0
	r.disk.HeaderSelected = selectable > 0 && picked == selectable
	r.disk.HeaderMixed = picked > 0 && picked < selectable
	r.disk.CanRequestDelete = r.disk.SelectedCount > 0
}

// diskDeletePruneProof probes standalone file targets for multi-link hard links
// before deletion. Directory contents are not probed: the bounded accounting
// error is accepted silently rather than costing a pre-deletion tree walk.
func diskDeletePruneProof(tree *diskindex.SizeTree, targets []core.ArbitraryTarget) diskindex.PruneProof {
	proof := diskindex.PruneProofExact
	for _, target := range targets {
		id, ok := tree.FindNodeByPath(target.Path)
		if !ok || tree.IsDir(id) {
			continue
		}
		if multi, known := platform.FileHasMultipleLinks(target.Path); multi || !known {
			return diskindex.PruneProofMultiLink
		}
	}
	return proof
}
