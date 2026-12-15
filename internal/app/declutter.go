package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func (r *Root) scanDeclutter() {
	if r.busy() {
		return
	}
	home, ok := platform.UserHome()
	if !ok {
		r.message("无法确定用户内容目录。", "User content roots are unavailable.")
		return
	}
	// Match the Rust content search scope; overlapping known folders would
	// duplicate candidates and change duplicate/photo grouping.
	roots := []string{home}
	indexTree, owner, knownVolumes, staleMounts := r.snapshotDeclutterIndex(home)
	r.declutter.Scanning = true
	r.message("正在利用索引与多线程深度扫描大文件、重复文件与相似图片...", "Scanning for large files, duplicates and similar photos (indexed)...")
	r.start(false, nil, func(ctx context.Context) func() {
		started := time.Now()
		query := diskindex.NewFSIndexEngine(resolveDeclutterTree(home, indexTree, owner, knownVolumes, staleMounts))
		rules, err := rules.CurrentRules()
		if err != nil {
			return func() { r.declutter.Scanning = false; r.failure(err) }
		}
		downloadDir, _ := platform.DownloadsDir()
		downloads := core.ScanDownloads(ctx, rules, downloadDir, query)
		large := core.ScanLargeOldFiles(ctx, rules, roots, rules.Number("engine", "large_min_size", 50000000), query)
		duplicates := core.ScanDuplicateFiles(ctx, rules, roots, query)
		photos := core.ScanSimilarPhotos(ctx, rules, roots, query)
		authority := map[string]core.ArbitraryTarget{}
		add := func(path string) {
			if _, ok := authority[path]; !ok {
				authority[path] = core.CaptureArbitraryTarget(path)
			}
		}
		for _, i := range downloads {
			add(i.Path)
		}
		for _, i := range large {
			add(i.Path)
		}
		for _, g := range duplicates {
			for _, i := range g.Files {
				add(i.Path)
			}
		}
		for _, g := range photos {
			for _, i := range g.Photos {
				add(i.Path)
			}
		}
		thumbnails := loadDeclutterThumbnails(ctx, photos)
		cancelled := ctx.Err()
		elapsed := time.Since(started).Seconds()
		return func() {
			r.declutter.Scanning = false
			if cancelled != nil {
				r.failure(cancelled)
				return
			}
			r.declutter.Scanned = true
			r.declutter.Shown = nil
			r.declutter.Downloads = downloads
			r.declutter.LargeFiles = large
			r.declutter.Duplicates = duplicates
			r.setDeclutterPhotos(photos)
			r.declutter.Thumbnails = thumbnails
			r.declutter.ScanElapsedSecs = &elapsed
			r.declutterAuthority = authority
			r.filterLarge()
			core.ReleaseMemoryToOS()
		}
	})
}

func (r *Root) filterLarge() {
	r.declutter.FilteredLargeIndices = nil
	for i, f := range r.declutter.LargeFiles {
		if f.Size >= r.declutter.MinSizeFilter && (r.declutter.KindFilter == nil || f.IconType == *r.declutter.KindFilter) {
			r.declutter.FilteredLargeIndices = append(r.declutter.FilteredLargeIndices, i)
		}
	}
}

func (r *Root) declutterActions() view.DeclutterPageActions {
	return view.DeclutterPageActions{SetTab: func(t view.DeclutterTab) { r.declutter.Tab = t }, Scan: r.scanDeclutter, ShowMore: r.declutter.ShowMore,
		CycleSizeFilter: func() {
			values := []uint64{0, 100000000, 500000000, 1000000000}
			next := uint64(0)
			for i, v := range values {
				if v == r.declutter.MinSizeFilter {
					next = values[(i+1)%len(values)]
				}
			}
			r.declutter.MinSizeFilter = next
			r.filterLarge()
		}, CycleKindFilter: func() {
			if r.declutter.KindFilter == nil {
				n := 0
				r.declutter.KindFilter = &n
			} else {
				n := *r.declutter.KindFilter + 1
				if n > 3 {
					r.declutter.KindFilter = nil
				} else {
					r.declutter.KindFilter = &n
				}
			}
			r.filterLarge()
		}, ClearFilters: func() { r.declutter.MinSizeFilter = 0; r.declutter.KindFilter = nil; r.filterLarge() },
		ToggleDownload: func(i int) {
			if !r.busy() && i >= 0 && i < len(r.declutter.Downloads) {
				r.declutter.Downloads[i].Selected = !r.declutter.Downloads[i].Selected
			}
		}, ToggleLargeFile: func(i int) {
			if !r.busy() && i >= 0 && i < len(r.declutter.LargeFiles) {
				r.declutter.LargeFiles[i].Selected = !r.declutter.LargeFiles[i].Selected
			}
		},
		ToggleDuplicate: func(g, i int) {
			if !r.busy() && g >= 0 && g < len(r.declutter.Duplicates) && i >= 0 && i < len(r.declutter.Duplicates[g].Files) {
				r.declutter.Duplicates[g].Files[i].Selected = !r.declutter.Duplicates[g].Files[i].Selected
			}
		}, TogglePhoto: func(g, i int) {
			if !r.busy() && g >= 0 && g < len(r.declutter.Photos) && i >= 0 && i < len(r.declutter.Photos[g].Photos) {
				r.declutter.Photos[g].Photos[i].Selected = !r.declutter.Photos[g].Photos[i].Selected
			}
		},
		TogglePhotoGroup: func(i int) { r.declutter.ExpandedPhotoGroups[i] = !r.declutter.ExpandedPhotoGroups[i] }, KeepNewestDuplicates: func() { r.keepDuplicates(true) }, KeepOldestDuplicates: func() { r.keepDuplicates(false) }, SmartSelectPhotos: r.keepBestPhotos,
		KeepBestPhotos: func(g int) { r.selectPhotos(g, true) }, KeepAllPhotos: func(g int) { r.selectPhotos(g, false) },
		ClearSelection: r.clearDeclutter, RequestRemoveSelected: r.requestDeclutterClean, Reveal: r.reveal, Open: r.open, CopyPath: r.copy,
	}
}

func (r *Root) keepDuplicates(newest bool) {
	if r.busy() {
		return
	}
	for g := range r.declutter.Duplicates {
		files := r.declutter.Duplicates[g].Files
		best := 0
		for i := range files {
			if newest && files[i].ModifiedAtSecs > files[best].ModifiedAtSecs || !newest && files[i].ModifiedAtSecs < files[best].ModifiedAtSecs {
				best = i
			}
		}
		for i := range files {
			files[i].Selected = i != best
		}
	}
}
func (r *Root) selectPhotos(g int, best bool) {
	if r.busy() || g < 0 || g >= len(r.declutter.Photos) {
		return
	}
	for i := range r.declutter.Photos[g].Photos {
		p := &r.declutter.Photos[g].Photos[i]
		p.Selected = best && !p.IsBestShot
	}
}
func (r *Root) keepBestPhotos() {
	for g := range r.declutter.Photos {
		r.selectPhotos(g, true)
	}
}

func (r *Root) declutterPaths(tab view.DeclutterTab) []string {
	var paths []string
	add := func(path string, on bool) {
		if on {
			paths = append(paths, path)
		}
	}
	switch tab {
	case view.DeclutterDownloads:
		for _, i := range r.declutter.Downloads {
			add(i.Path, i.Selected)
		}
	case view.DeclutterLargeFiles:
		for _, i := range r.declutter.LargeFiles {
			add(i.Path, i.Selected)
		}
	case view.DeclutterDuplicates:
		for _, g := range r.declutter.Duplicates {
			for _, i := range g.Files {
				add(i.Path, i.Selected)
			}
		}
	case view.DeclutterSimilarPhotos:
		for _, g := range r.declutter.Photos {
			for _, i := range g.Photos {
				add(i.Path, i.Selected)
			}
		}
	}
	return paths
}

func (r *Root) clearDeclutter(tab view.DeclutterTab) {
	if r.busy() {
		return
	}
	switch tab {
	case view.DeclutterDownloads:
		for i := range r.declutter.Downloads {
			r.declutter.Downloads[i].Selected = false
		}
	case view.DeclutterLargeFiles:
		for i := range r.declutter.LargeFiles {
			r.declutter.LargeFiles[i].Selected = false
		}
	case view.DeclutterDuplicates:
		for g := range r.declutter.Duplicates {
			for i := range r.declutter.Duplicates[g].Files {
				r.declutter.Duplicates[g].Files[i].Selected = false
			}
		}
	case view.DeclutterSimilarPhotos:
		for g := range r.declutter.Photos {
			r.selectPhotos(g, false)
		}
	}
}

func (r *Root) requestDeclutterClean(tab view.DeclutterTab) {
	if r.busy() || !r.declutter.Scanned {
		return
	}
	// Duplicates are identical: selecting every copy leaves no copy of the data.
	if tab == view.DeclutterDuplicates {
		for _, g := range r.declutter.Duplicates {
			if len(g.Files) > 0 && !slices.ContainsFunc(g.Files, func(f core.DuplicateFileItem) bool { return !f.Selected }) {
				r.message(fmt.Sprintf("「%s」的所有副本都被勾选了，至少保留一份；未清理。", g.Filename), fmt.Sprintf("Every copy of \"%s\" is selected; keep at least one. Nothing was cleaned.", g.Filename))
				return
			}
		}
	}
	// Similar photos differ, so removing a whole group can be deliberate; say so.
	warning := ""
	if tab == view.DeclutterSimilarPhotos {
		whole := 0
		for _, g := range r.declutter.Photos {
			if len(g.Photos) > 0 && !slices.ContainsFunc(g.Photos, func(p core.PhotoItem) bool { return !p.Selected }) {
				whole++
			}
		}
		if whole > 0 {
			warning = r.tr(fmt.Sprintf("注意：有 %d 组相似照片被整组勾选，清理后这些组不会留下任何一张。", whole), fmt.Sprintf("Note: %d similar-photo groups are selected as an entire group; no photo of those groups will remain.", whole))
		}
	}
	paths := r.declutterPaths(tab)
	var targets []core.ArbitraryTarget
	for _, path := range paths {
		t, ok := r.declutterAuthority[path]
		if !ok || t.Identity == nil {
			r.message("缺少扫描时的目标身份，必须重新扫描。", "Scan-time target identity is missing; rescan required.")
			return
		}
		targets = append(targets, t)
	}
	// Frozen authority is never recreated at acceptance, even if a file was replaced.
	// Rust prunes only what really left the disk; a rescan would re-list failed items as
	// if they were fresh results, which is what made a failed clean reappear once.
	r.requestArbitraryClean("declutter", targets, 0, warning, func(report core.CleanReport) { r.pruneDeclutter(tab, report) })
}

// pruneDeclutter drops the entries this clean really moved, keeping everything else so
// the list still shows what failed and the user can retry. The disk check runs off
// the UI thread: thousands of selected files each cost a stat after a batch clean.
func (r *Root) pruneDeclutter(tab view.DeclutterTab, report core.CleanReport) {
	failed := make(map[string]bool, len(report.Failed)+len(report.Manual))
	for _, f := range report.Failed {
		failed[f.Path] = true
	}
	for _, f := range report.Manual {
		failed[f.Path] = true
	}
	paths := r.declutterSelectedPaths(tab, failed)
	check := func(ctx context.Context) map[string]bool {
		gone := make(map[string]bool, len(paths))
		for _, path := range paths {
			if ctx.Err() != nil {
				return nil
			}
			if _, err := os.Stat(path); err != nil {
				gone[path] = true
			}
		}
		return gone
	}
	if len(paths) == 0 {
		r.applyDeclutterPrune(tab, nil, failed)
		return
	}
	if !r.start(false, nil, func(ctx context.Context) func() {
		gone := check(ctx)
		return func() { r.applyDeclutterPrune(tab, gone, failed) }
	}) {
		r.applyDeclutterPrune(tab, check(r.ctx), failed)
	}
}

// declutterSelectedPaths lists the rows a clean touched: selected and not
// reported failed. All three conditions of the prune matter: an unselected row
// was never touched, a failed row is still on disk, and a row reported OK may
// still be there (a delete that lied about success). Only these need a stat.
func (r *Root) declutterSelectedPaths(tab view.DeclutterTab, failed map[string]bool) []string {
	var paths []string
	add := func(path string, selected bool) {
		if selected && !failed[path] {
			paths = append(paths, path)
		}
	}
	switch tab {
	case view.DeclutterDownloads:
		for _, i := range r.declutter.Downloads {
			add(i.Path, i.Selected)
		}
	case view.DeclutterLargeFiles:
		for _, i := range r.declutter.LargeFiles {
			add(i.Path, i.Selected)
		}
	case view.DeclutterDuplicates:
		for _, g := range r.declutter.Duplicates {
			for _, i := range g.Files {
				add(i.Path, i.Selected)
			}
		}
	case view.DeclutterSimilarPhotos:
		for _, g := range r.declutter.Photos {
			for _, i := range g.Photos {
				add(i.Path, i.Selected)
			}
		}
	}
	return paths
}

func (r *Root) applyDeclutterPrune(tab view.DeclutterTab, gone, failed map[string]bool) {
	isGone := func(path string, selected bool) bool { return selected && !failed[path] && gone[path] }
	switch tab {
	case view.DeclutterDownloads:
		r.declutter.Downloads = slices.DeleteFunc(r.declutter.Downloads, func(i core.DownloadItem) bool {
			return isGone(i.Path, i.Selected)
		})
	case view.DeclutterLargeFiles:
		r.declutter.LargeFiles = slices.DeleteFunc(r.declutter.LargeFiles, func(i core.LargeFileItem) bool {
			return isGone(i.Path, i.Selected)
		})
		r.filterLarge()
	case view.DeclutterDuplicates:
		kept := r.declutter.Duplicates[:0]
		for _, g := range r.declutter.Duplicates {
			g.Files = slices.DeleteFunc(g.Files, func(f core.DuplicateFileItem) bool {
				return isGone(f.Path, f.Selected)
			})
			if len(g.Files) >= 2 {
				kept = append(kept, g)
			}
		}
		r.declutter.Duplicates = kept
	case view.DeclutterSimilarPhotos:
		kept := r.declutter.Photos[:0]
		for _, g := range r.declutter.Photos {
			g.Photos = slices.DeleteFunc(g.Photos, func(p core.PhotoItem) bool {
				return isGone(p.Path, p.Selected)
			})
			if len(g.Photos) >= 2 {
				kept = append(kept, g)
			}
		}
		r.declutter.Photos = kept
		// Group indices moved, so expanded rows would point at the wrong group.
		// Group indices shift after a prune; an empty map, never nil, so the next
		// expand click can write to it.
		r.declutter.ExpandedPhotoGroups = map[int]bool{}
	}
}

// setDeclutterPhotos replaces the photo groups. Expanded state is keyed by
// group index, so it cannot survive a new result set.
func (r *Root) setDeclutterPhotos(groups []core.PhotoGroup) {
	r.declutter.Photos = groups
	r.declutter.ExpandedPhotoGroups = map[int]bool{}
}

func (r *Root) staleMountKeys() map[string]bool {
	stale := map[string]bool{}
	if r.tree != nil && r.treeStale {
		if key := normMount(r.tree.Volume().MountPoint()); key != "" {
			stale[key] = true
		}
	}
	for mount, isStale := range r.searchTreeStale {
		if isStale {
			if key := normMount(mount); key != "" {
				stale[key] = true
			}
		}
	}
	return stale
}

// snapshotDeclutterIndex captures the freshest non-stale loaded tree covering
// home on the caller thread, plus immutable inputs for an optional worker-side
// Peek fallback.
func (r *Root) snapshotDeclutterIndex(home string) (*diskindex.SizeTree, diskOwner, []diskindex.VolumeID, map[string]bool) {
	stale := r.staleMountKeys()
	var best *diskindex.SizeTree
	bestLen := -1
	consider := func(tree *diskindex.SizeTree, treeStale bool) {
		if tree == nil || treeStale {
			return
		}
		mount := tree.Volume().MountPoint()
		key := normMount(mount)
		if key == "" || stale[key] || !mountContainsPath(mount, home) || len(key) <= bestLen {
			return
		}
		best = tree
		bestLen = len(key)
	}
	consider(r.tree, r.treeStale)
	for mount, tree := range r.searchTrees {
		consider(tree, r.searchTreeStale[mount])
	}
	if best != nil {
		return best, r.diskOwner, nil, stale
	}
	volumes := make([]diskindex.VolumeID, 0, len(r.disk.Volumes))
	for _, row := range r.disk.Volumes {
		volumes = append(volumes, row.ID)
	}
	return nil, r.diskOwner, volumes, stale
}

// resolveDeclutterTree picks the matching fresh volume tree for home, falling
// back to owner.Peek when no loaded tree matched. Stale trees and mounts are
// always rejected so Declutter falls back cleanly to live walk.
func resolveDeclutterTree(home string, tree *diskindex.SizeTree, owner diskOwner, volumes []diskindex.VolumeID, stale map[string]bool) *diskindex.SizeTree {
	if tree != nil {
		if peek, ok := owner.(peekDiskOwner); ok {
			scan := peek.Peek(tree.Volume())
			if scan == nil || scan.Tree == nil || scan.Stale || scan.Incomplete {
				return nil
			}
			return scan.Tree
		}
		return tree
	}
	peek, ok := owner.(peekDiskOwner)
	if !ok {
		return nil
	}
	if len(volumes) == 0 {
		volumes = sizeCandidateVolumes(platform.ListVolumes())
	}
	var best *diskindex.SizeTree
	bestLen := -1
	for _, v := range volumes {
		key := normMount(v.MountPoint())
		if key == "" || stale[key] || !mountContainsPath(v.MountPoint(), home) || len(key) <= bestLen {
			continue
		}
		scan := peek.Peek(v)
		if scan == nil || scan.Tree == nil || scan.Stale || scan.Incomplete {
			continue
		}
		treeKey := normMount(scan.Tree.Volume().MountPoint())
		if treeKey == "" || stale[treeKey] || !mountContainsPath(scan.Tree.Volume().MountPoint(), home) {
			continue
		}
		best = scan.Tree
		bestLen = len(key)
	}
	return best
}
