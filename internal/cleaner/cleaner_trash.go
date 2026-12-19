package cleaner

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// EmptyTrash keeps filesystem deletion in core: native adapters supply only
// trusted user roots and the Windows shell notification, not recursive policy.
func EmptyTrash(p *CleanProgress, record func(CleanFailure, CleanResult)) {
	emit := func(target CleanFailure, res CleanResult) {
		if record != nil {
			record(target, res)
		}
	}
	if p.Cancelled() {
		return
	}
	if err := platform.EmptyTrashShell(); err != nil {
		emit(CleanFailure{ID: "recycle_bin"}, CleanFailed)
	}
	for _, dir := range platform.TrashDirectories() {
		if p.Cancelled() {
			break
		}
		if runtime.GOOS != "windows" {
			if _, err := os.Lstat(dir); os.IsNotExist(err) {
				continue
			}
			CleanDirContents(dir, p, record)
			continue
		}
		md, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !md.IsDir() || IsLink(md) {
			emit(CleanFailure{Path: dir}, p.fail(dir, FailUnverified))
			continue
		}
		children, parent, hasParent, err := enumerateCleanEntries(dir, p)
		if err != nil {
			emit(CleanFailure{Path: dir}, p.fail(dir, ioFailReason(err)))
			continue
		}
		parentOK, checked := cleanEntryBindings(dir, parent, hasParent, children, p, false, IsOpen)
		for i, c := range children {
			if p.Cancelled() {
				return
			}
			if !platform.IsRecycleJunkEntry(filepath.Base(c.path)) {
				continue
			}
			if !checked[i] {
				if reason, keep := classifyUncheckedChild(parentOK, c); keep {
					emit(CleanFailure{Path: c.path}, p.fail(c.path, reason))
				} else {
					emit(CleanFailure{Path: c.path}, CleanSkipped)
				}
				continue
			}
			emit(CleanFailure{Path: c.path}, DeleteTree(c.path, p))
		}
	}
}
