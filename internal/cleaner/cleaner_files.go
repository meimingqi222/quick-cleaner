package cleaner

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func ioFailReason(err error) FailReason {
	if runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33)) || errors.Is(err, syscall.Errno(1224))) {
		return FailInUse
	}
	if errors.Is(err, os.ErrPermission) {
		return FailAccessDenied
	}
	return FailOther
}

func isDirNotEmpty(err error) bool {
	if runtime.GOOS == "windows" {
		return errors.Is(err, syscall.Errno(145))
	}
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}

func removeWithReadonlyRetry(path string, remove func(string) error) error {
	err := remove(path)
	if err == nil {
		return nil
	}
	if md, statErr := os.Lstat(path); statErr == nil && !IsLink(md) && md.Mode().Perm()&0200 == 0 {
		_ = os.Chmod(path, md.Mode().Perm()|0200)
	}
	return remove(path)
}

// Access recovery is local to the failed object and its unprotected parent;
// a nonempty directory never authorizes recursively rewriting its ACLs.
func removeForcing(path string, remove func(string) error) error {
	err := removeWithReadonlyRetry(path, remove)
	if err == nil || !errors.Is(err, os.ErrPermission) {
		return err
	}
	_ = platform.ForceDeleteAccess(path)
	if retry := removeWithReadonlyRetry(path, remove); retry == nil {
		return nil
	}
	parent := filepath.Dir(path)
	if parent != path && !IsProtected(parent) {
		_ = platform.ForceDeleteAccess(parent)
		if retry := removeWithReadonlyRetry(path, remove); retry == nil {
			return nil
		}
	}
	return err
}

// CleanFile deletes a regular file through the per-leaf exclusive occupancy gate.
func CleanFile(path string, size uint64, p *CleanProgress) CleanResult {
	return cleanFile(path, size, p)
}

// Regular files go through the exclusive delete: on Windows that is the
// per-leaf occupancy gate which lets a target clean around locked files.
func cleanFile(path string, size uint64, p *CleanProgress) CleanResult {
	if p.Cancelled() || IsProtected(path) {
		return CleanSkipped
	}
	p.Note(path)
	if err := removeForcing(path, platform.RemoveFileExclusive); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CleanSkipped
		}
		return p.fail(path, ioFailReason(err))
	}
	p.Files.Add(1)
	p.Bytes.Add(size)
	return CleanOK
}

type cleanEntry struct {
	path        string
	size        uint64
	identity    TargetIdentity
	hasIdentity bool
	link, dir   bool
}

func enumerateCleanEntries(dir string) ([]cleanEntry, TargetIdentity, bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrPermission) {
		_ = platform.ForceDeleteAccess(dir)
		entries, err = os.ReadDir(dir)
	}
	if err != nil {
		return nil, TargetIdentity{}, false, err
	}
	type statEntry struct {
		info os.FileInfo
		err  error
	}
	statCache := make(map[string]statEntry, 16)
	cachedLstat := func(p string) (os.FileInfo, error) {
		if hit, ok := statCache[p]; ok {
			return hit.info, hit.err
		}
		info, err := os.Lstat(p)
		statCache[p] = statEntry{info: info, err: err}
		return info, err
	}
	parent, hasParent := captureIdentityUsing(dir, cachedLstat)
	children := make([]cleanEntry, 0, len(entries))
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		md, err := entry.Info()
		// Windows enumeration reports directory lengths differently from
		// Lstat; identity rechecks must use the same metadata representation.
		if entry.IsDir() {
			md, err = cachedLstat(path)
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, parent, hasParent, err
		}
		link := IsLink(md)
		isDir := md.IsDir()
		var id TargetIdentity
		var ok bool
		if isDir && !link {
			id, ok = captureIdentityUsing(path, cachedLstat)
		} else {
			id, ok = IdentityFromMetadata(md)
		}
		children = append(children, cleanEntry{path: path, size: platform.AllocatedFileSize(md), identity: id, hasIdentity: ok, link: link, dir: isDir})
	}
	return children, parent, hasParent, nil
}

func cleanEntryBindings(dir string, parent TargetIdentity, hasParent bool, children []cleanEntry) (bool, []bool) {
	checked := make([]bool, len(children))
	// All bindings are checked before deletion changes Windows directory mtimes.
	if !hasParent || !parent.Recheck(dir) {
		return false, checked
	}
	for i, c := range children {
		checked[i] = c.hasIdentity && c.identity.Recheck(c.path)
	}
	return true, checked
}

// classifyUncheckedChild distinguishes a concurrently vanished temp file or an
// actively appended log/cache file from a replaced directory/link target.
func classifyUncheckedChild(parentOK bool, c cleanEntry) (FailReason, bool) {
	if !parentOK {
		return FailChanged, true
	}
	info, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err == nil && !c.dir && !c.link && !info.IsDir() && !IsLink(info) {
		return FailInUse, true
	}
	return FailChanged, true
}

func cleanFileFamiliesProbing(files []cleanEntry, p *CleanProgress, liveDB func(string) bool) []string {
	groups := make(map[string][]cleanEntry)
	for _, f := range files {
		key, ok := SQLiteFamilyKey(filepath.Base(f.path))
		if !ok {
			key = f.path
		}
		groups[key] = append(groups[key], f)
	}
	var families [][]cleanEntry
	for _, members := range groups {
		families = append(families, members)
	}
	failures := make([][]string, len(families))
	p.CleanParallel(len(families), func(i int) { failures[i] = cleanFileFamilyProbing(families[i], p, liveDB) })
	var failed []string
	for _, paths := range failures {
		failed = append(failed, paths...)
	}
	return failed
}

func cleanFileFamilyProbing(members []cleanEntry, p *CleanProgress, liveDB func(string) bool) []string {
	var failed []string
	sort.SliceStable(members, func(i, j int) bool {
		return IsSQLiteCompanionName(filepath.Base(members[i].path)) && !IsSQLiteCompanionName(filepath.Base(members[j].path))
	})
	hasCompanion, hasMain := false, false
	mainPath := ""
	for _, f := range members {
		if IsSQLiteCompanionName(filepath.Base(f.path)) {
			hasCompanion = true
		} else {
			hasMain = true
			mainPath = f.path
		}
	}
	if hasCompanion && hasMain && liveDB(mainPath) {
		for _, f := range members {
			p.fail(f.path, FailInUse)
			failed = append(failed, f.path)
		}
		return failed
	}
	var companionFailures []string
	for _, f := range members {
		companion := IsSQLiteCompanionName(filepath.Base(f.path))
		if !companion && len(companionFailures) > 0 {
			// The main file is kept because its companion is; it inherits
			// that companion's skip-or-error class.
			p.failParent(f.path, companionFailures)
			failed = append(failed, f.path)
			continue
		}
		if cleanFile(f.path, f.size, p) == CleanFailed {
			failed = append(failed, f.path)
			if companion {
				companionFailures = append(companionFailures, f.path)
			}
		}
	}
	return failed
}

// DeleteTree is the single recursive permanent-delete exit. Links are unlinked,
// never traversed; every recursive level asks the central safety policy again.
func DeleteTree(path string, p *CleanProgress) CleanResult {
	return deleteTreeProbing(path, p, IsLiveDatabase)
}

func deleteTreeProbing(path string, p *CleanProgress, liveDB func(string) bool) CleanResult {
	if p.Cancelled() || IsProtected(path) || IsVirtualPath(path) {
		return CleanSkipped
	}
	md, err := os.Lstat(path)
	if err != nil {
		return CleanSkipped
	}
	if IsLink(md) {
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return CleanSkipped
			}
			return p.fail(path, ioFailReason(err))
		}
		p.Files.Add(1)
		return CleanOK
	}
	if !md.IsDir() {
		return cleanFile(path, platform.AllocatedFileSize(md), p)
	}
	p.Note(path)
	children, parent, hasParent, err := enumerateCleanEntries(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CleanSkipped
		}
		return p.fail(path, ioFailReason(err))
	}
	parentOK, checked := cleanEntryBindings(path, parent, hasParent, children)
	var files, dirs []cleanEntry
	var failed []string
	for i, c := range children {
		if !checked[i] {
			if reason, keep := classifyUncheckedChild(parentOK, c); keep {
				p.fail(c.path, reason)
				failed = append(failed, c.path)
			}
			continue
		}
		if c.dir || c.link {
			dirs = append(dirs, c)
		} else {
			files = append(files, c)
		}
	}
	failed = append(failed, cleanFileFamiliesProbing(files, p, liveDB)...)
	results := make([]CleanResult, len(dirs))
	p.CleanParallel(len(dirs), func(i int) { results[i] = deleteTreeProbing(dirs[i].path, p, liveDB) })
	for i, d := range dirs {
		if results[i] == CleanFailed {
			failed = append(failed, d.path)
		}
	}
	if p.Cancelled() {
		return CleanSkipped
	}
	if len(failed) > 0 {
		// A child stayed, so the directory is not empty; its class follows
		// the children rather than the inevitable "directory not empty".
		return p.failParent(path, failed)
	}
	if err := removeForcing(path, os.Remove); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CleanOK
		}
		if isDirNotEmpty(err) {
			return p.fail(path, FailInUse)
		}
		return p.fail(path, ioFailReason(err))
	}
	return CleanOK
}

func CleanPath(path string, p *CleanProgress) CleanResult {
	return cleanPathProbing(path, p, IsLiveDatabase)
}

// CleanPathProbing permanently removes path using a custom live-database gate.
func CleanPathProbing(path string, p *CleanProgress, liveDB func(string) bool) CleanResult {
	return cleanPathProbing(path, p, liveDB)
}

func cleanPathProbing(path string, p *CleanProgress, liveDB func(string) bool) CleanResult {
	if IsVirtualPath(path) || p.Cancelled() {
		return CleanSkipped
	}
	if _, err := os.Lstat(path); err != nil {
		return CleanSkipped
	}
	if IsProtected(path) {
		return CleanSkipped
	}
	if liveDB(path) {
		return p.fail(path, FailInUse)
	}
	return deleteTreeProbing(path, p, liveDB)
}

func RootIdentityHolds(path string, identity *TargetIdentity) bool {
	return identity != nil && identity.Recheck(path)
}

func CleanDirContents(dir string, p *CleanProgress, record func(CleanFailure, CleanResult)) {
	emit := func(path string, res CleanResult) {
		if record != nil {
			record(CleanFailure{Path: path}, res)
		}
	}
	md, err := os.Lstat(dir)
	if err != nil {
		emit(dir, CleanSkipped)
		return
	}
	if IsLink(md) || !md.IsDir() {
		emit(dir, p.fail(dir, FailChanged))
		return
	}
	if IsContentsProtected(dir) || p.Cancelled() {
		emit(dir, CleanSkipped)
		return
	}
	children, parent, hasParent, err := enumerateCleanEntries(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			emit(dir, CleanSkipped)
			return
		}
		emit(dir, p.fail(dir, ioFailReason(err)))
		return
	}
	parentOK, checked := cleanEntryBindings(dir, parent, hasParent, children)
	for i, c := range children {
		if p.Cancelled() {
			emit(c.path, CleanSkipped)
			continue
		}
		if !checked[i] {
			if reason, keep := classifyUncheckedChild(parentOK, c); keep {
				emit(c.path, p.fail(c.path, reason))
			} else {
				emit(c.path, CleanSkipped)
			}
			continue
		}
		emit(c.path, CleanPath(c.path, p))
	}
}

func Dispose(path string, disposal Disposal, p *CleanProgress) CleanResult {
	switch disposal {
	case Permanent:
		return CleanPath(path, p)
	case RecycleBin:
		return recyclePathWith(path, p, platform.MoveToTrash)
	default:
		return p.fail(path, FailOther)
	}
}

// RecyclePathWith moves path to the recycle bin using a caller-supplied move adapter.
func RecyclePathWith(path string, p *CleanProgress, move func(string) error) CleanResult {
	return recyclePathWith(path, p, move)
}

func recyclePathWith(path string, p *CleanProgress, move func(string) error) CleanResult {
	return recyclePathProbing(path, p, move, IsLiveDatabase)
}

// ResidualDisposeRelaxed is the disposal for residuals whose writer's launchd
// job was just booted out in this cleanup. The freshness leg of the database
// guard means "a daemon wrote moments ago"; with the job unloaded it can only
// mean "it wrote before shutdown", so the occupancy probe alone decides.
func ResidualDisposeRelaxed(path string, disposal Disposal, p *CleanProgress) CleanResult {
	return residualDisposeRelaxed(path, disposal, p)
}

func residualDisposeRelaxed(path string, disposal Disposal, p *CleanProgress) CleanResult {
	switch disposal {
	case Permanent:
		return cleanPathProbing(path, p, isLiveDatabaseOccupied)
	case RecycleBin:
		return recyclePathProbing(path, p, platform.MoveToTrash, isLiveDatabaseOccupied)
	default:
		return p.fail(path, FailOther)
	}
}

// RecyclePathProbing moves path to the recycle bin using explicit move and live-database hooks.
func RecyclePathProbing(path string, p *CleanProgress, move func(string) error, liveDB func(string) bool) CleanResult {
	return recyclePathProbing(path, p, move, liveDB)
}

func recyclePathProbing(path string, p *CleanProgress, move func(string) error, liveDB func(string) bool) CleanResult {
	if p.Cancelled() || IsVirtualPath(path) || IsProtected(path) {
		return CleanSkipped
	}
	if _, err := os.Lstat(path); err != nil {
		return CleanSkipped
	}
	if liveDB(path) {
		return p.fail(path, FailInUse)
	}
	p.Note(path)
	if err := move(path); err != nil {
		return p.fail(path, ioFailReason(err))
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return p.fail(path, FailUnverified)
	}
	// Recycling relocates bytes; it never counts as released disk space.
	p.Files.Add(1)
	return CleanOK
}
