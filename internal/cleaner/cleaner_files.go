package cleaner

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func ioFailReason(err error) FailReason {
	if errors.Is(err, platform.ErrIdentityChanged) {
		// The file changed after enumeration (e.g. actively appended);
		// keep it and report as in use, like an unchecked leaf.
		return FailInUse
	}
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
	if !errors.Is(err, os.ErrPermission) {
		return err
	}
	md, statErr := os.Lstat(path)
	if statErr != nil || IsLink(md) || md.Mode().Perm()&0200 != 0 {
		return err
	}
	if runtime.GOOS == "windows" && !md.IsDir() {
		if links, _, known := platform.DevEnvStorageFileInfo(path); !known || links != 1 {
			return err
		}
	}
	if os.Chmod(path, md.Mode().Perm()|0200) != nil {
		return err
	}
	return remove(path)
}

func removeForcing(path string, remove func(string) error) error {
	err := removeWithReadonlyRetry(path, remove)
	if errors.Is(err, os.ErrPermission) && repairDeleteAccess(path) {
		return removeWithReadonlyRetry(path, remove)
	}
	return err
}

// CleanFile deletes a regular file through the per-leaf exclusive occupancy gate.
func CleanFile(path string, size uint64, p *CleanProgress) CleanResult {
	if !p.safeParents(path, false) || p.updateCacheBlocked(path) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return CleanSkipped
		}
		return p.fail(path, FailUnverified)
	}
	return cleanFile(path, size, p)
}

// Regular files go through the exclusive delete: on Windows that is the
// per-leaf occupancy gate which lets a target clean around locked files.
func cleanFile(path string, size uint64, p *CleanProgress) CleanResult {
	return cleanFileRemove(path, size, p, platform.RemoveFileExclusive)
}

// Windows verifies the exclusive handle. Unix rechecks device and inode
// immediately before unlink, including after permission retries.
func cleanFileVerified(f cleanEntry, p *CleanProgress) CleanResult {
	if !f.hasIdentity {
		return p.fail(f.path, FailUnverified)
	}
	return cleanFileRemove(f.path, f.size, p, func(path string) error {
		return f.identity.removeVerified(path)
	})
}

func cleanFileRemove(path string, size uint64, p *CleanProgress, remove func(string) error) CleanResult {
	if IsProtected(path) {
		return p.ProtectedSkip()
	}
	if p.Cancelled() {
		return CleanSkipped
	}
	p.Note(path)
	if err := removeForcing(path, remove); err != nil {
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
	metadataErr error
	created     int64
}

func enumerateCleanEntries(dir string, p *CleanProgress) ([]cleanEntry, TargetIdentity, bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrPermission) && repairDeleteAccess(dir) {
		entries, err = os.ReadDir(dir)
	}
	if err != nil {
		return nil, TargetIdentity{}, false, err
	}
	parent, hasParent := captureIdentityUsing(dir, nil)
	// Per-entry metadata is the serial part of enumeration on large dirs;
	// fan it out over the shared bounded slots (inline when slots are held
	// by ancestors, so nesting cannot deadlock).
	children := make([]cleanEntry, len(entries))

	p.CleanParallel(len(entries), func(i int) {
		if p.Cancelled() {
			return
		}
		entry := entries[i]
		path := filepath.Join(dir, entry.Name())
		md, err := entry.Info()
		// Windows enumeration reports directory lengths differently from
		// Lstat; identity rechecks must use the same metadata representation.
		if entry.IsDir() {
			md, err = os.Lstat(path)
		}
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				children[i] = cleanEntry{path: path, metadataErr: err}
			}
			return
		}
		link := IsLink(md)
		isDir := md.IsDir()
		var id TargetIdentity
		var ok bool
		if isDir && !link {
			id, ok = captureIdentityUsing(path, func(candidate string) (os.FileInfo, error) {
				if candidate == path {
					return md, nil
				}
				return os.Lstat(candidate)
			})
		} else {
			id, ok = IdentityFromMetadata(md)
		}
		children[i] = cleanEntry{path: path, size: platform.AllocatedFileSize(md), identity: id, hasIdentity: ok, link: link, dir: isDir, created: creationSeconds(md)}
	})
	out := children[:0]
	for _, c := range children {
		if c.path != "" {
			out = append(out, c)
		}
	}
	return out, parent, hasParent, nil
}

// cleanEntryBindings verifies the parent once and every child before any
// deletion in this directory (deletion changes Windows directory mtimes).
// When deferFileCheck is set, regular files are only marked captured here
// and verified against their enumeration identity inside the exclusive
// delete open instead; directories and links are still rechecked here.
func cleanEntryBindings(dir string, parent TargetIdentity, hasParent bool, children []cleanEntry, p *CleanProgress, deferFileCheck bool, probeOpen func(string) (bool, bool)) (bool, []bool) {
	checked := make([]bool, len(children))
	if !hasParent || !parent.Recheck(dir) {
		return false, checked
	}
	p.CleanParallel(len(children), func(i int) {
		c := children[i]
		if runtime.GOOS == "windows" && deferFileCheck && !c.dir && !c.link {
			checked[i] = c.hasIdentity
			return
		}
		checked[i] = c.hasIdentity && c.identity.Recheck(c.path)
	})
	protectDatabaseFamilies(children, checked, probeOpen)
	return true, checked
}

func protectDatabaseFamilies(children []cleanEntry, checked []bool, probeOpen func(string) (bool, bool)) {
	// A bad binding, protected file or lock belongs to the whole SQLite
	// family. A companion can identify an extensionless main file (Cookies).
	var families map[string][]int
	for i, c := range children {
		name := filepath.Base(c.path)
		if !IsSQLiteCompanionName(name) {
			continue
		}
		key, _ := SQLiteFamilyKey(name)
		if families == nil {
			families = map[string][]int{}
		}
		families[key] = append(families[key], i)
	}
	if len(families) > 0 {
		for i, c := range children {
			name := sqliteASCIILower(filepath.Base(c.path))
			if members, ok := families[name]; ok {
				families[name] = append(members, i)
			}
		}
		for key, members := range families {
			blocked := false
			if _, recognized := SQLiteFamilyKey(key); !recognized && len(members) > 1 {
				// The normal stale-database check cannot establish vacancy for this shape.
				blocked = true
			}
			for _, i := range members {
				c := children[i]
				if blocked || !checked[i] || c.link || c.dir || IsProtected(c.path) {
					blocked = true
					break
				}
				if busy, known := probeOpen(c.path); busy || !known {
					blocked = true
					break
				}
			}
			if blocked {
				for _, i := range members {
					checked[i] = false
				}
			}
		}
	}
}

// classifyUncheckedChild distinguishes a concurrently vanished temp file or an
// actively appended log/cache file from a replaced directory/link target.
func classifyUncheckedChild(parentOK bool, c cleanEntry) (FailReason, bool) {
	if !parentOK {
		return FailChanged, true
	}
	if c.metadataErr != nil {
		return ioFailReason(c.metadataErr), true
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
	p.CleanParallel(len(families), func(i int) { failures[i] = cleanFileFamilyProbing(families[i], p, liveDB, nil) })
	var failed []string
	for _, paths := range failures {
		failed = append(failed, paths...)
	}
	return failed
}

func cleanFileFamilyProbing(members []cleanEntry, p *CleanProgress, liveDB func(string) bool, emit func(string, CleanResult)) []string {
	var failed []string
	record := func(path string, result CleanResult) {
		if result == CleanFailed {
			failed = append(failed, path)
		}
		if emit != nil {
			emit(path, result)
		}
	}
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
			record(f.path, p.fail(f.path, FailInUse))
		}
		return failed
	}
	var companionFailures []string
	for _, f := range members {
		companion := IsSQLiteCompanionName(filepath.Base(f.path))
		if !companion && len(companionFailures) > 0 {
			// The main file is kept because its companion is; it inherits
			// that companion's skip-or-error class.
			record(f.path, p.failParent(f.path, companionFailures))
			continue
		}
		result := cleanFileVerified(f, p)
		record(f.path, result)
		if result == CleanFailed && companion {
			companionFailures = append(companionFailures, f.path)
		}
	}
	return failed
}

// DeleteTree is the single recursive permanent-delete exit. Links are unlinked,
// never traversed; every recursive level asks the central safety policy again.
func DeleteTree(path string, p *CleanProgress) CleanResult {
	if !p.safeParents(path, false) || p.updateCacheBlocked(path) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return CleanSkipped
		}
		return p.fail(path, FailUnverified)
	}
	return deleteTreeProbing(path, p, IsLiveDatabase, IsOpen)
}

func deleteTreeProbing(path string, p *CleanProgress, liveDB func(string) bool, probeOpen func(string) (bool, bool)) CleanResult {
	if IsProtected(path) {
		return p.ProtectedSkip()
	}
	if p.Cancelled() || IsVirtualPath(path) {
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
	children, parent, hasParent, err := enumerateCleanEntries(path, p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CleanSkipped
		}
		return p.fail(path, ioFailReason(err))
	}
	parentOK, checked := cleanEntryBindings(path, parent, hasParent, children, p, true, probeOpen)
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
	p.CleanParallel(len(dirs), func(i int) {
		d := dirs[i]
		if !d.identity.Recheck(d.path) {
			results[i] = p.fail(d.path, FailChanged)
			return
		}
		results[i] = deleteTreeProbing(d.path, p, liveDB, probeOpen)
	})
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
	return cleanPathProbing(path, p, IsLiveDatabase, IsOpen)
}

// CleanPathProbing permanently removes path using custom live-database and
// vacancy probes; the family guard must see the same vacancy evidence.
func CleanPathProbing(path string, p *CleanProgress, liveDB func(string) bool, probeOpen func(string) (bool, bool)) CleanResult {
	return cleanPathProbing(path, p, liveDB, probeOpen)
}

func cleanPathProbing(path string, p *CleanProgress, liveDB func(string) bool, probeOpen func(string) (bool, bool)) CleanResult {
	if IsVirtualPath(path) || p.Cancelled() {
		return CleanSkipped
	}
	if _, err := os.Lstat(path); err != nil {
		return CleanSkipped
	}
	if IsProtected(path) {
		return p.ProtectedSkip()
	}
	if !p.safeParents(path, false) || p.updateCacheBlocked(path) {
		return p.fail(path, FailUnverified)
	}
	if liveDB(path) {
		return p.fail(path, FailInUse)
	}
	return deleteTreeProbing(path, p, liveDB, probeOpen)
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
	cleanContentsBefore(dir, p, defaultPolicy().contentsCutoff(dir, time.Now()), emit)
}

func cleanContentsBefore(dir string, p *CleanProgress, cutoff int64, emit func(string, CleanResult)) {
	md, err := os.Lstat(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			emit(dir, p.fail(dir, ioFailReason(err)))
			return
		}
		emit(dir, CleanSkipped)
		return
	}
	if IsLink(md) || !md.IsDir() {
		emit(dir, p.fail(dir, FailChanged))
		return
	}
	if IsContentsProtected(dir) {
		emit(dir, p.ProtectedSkip())
		return
	}
	if p.Cancelled() {
		emit(dir, CleanSkipped)
		return
	}
	if !p.safeParents(dir, true) || p.updateCacheBlocked(dir) {
		emit(dir, p.fail(dir, FailUnverified))
		return
	}
	children, parent, hasParent, err := enumerateCleanEntries(dir, p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			emit(dir, CleanSkipped)
			return
		}
		emit(dir, p.fail(dir, ioFailReason(err)))
		return
	}
	cleanContentsEntries(dir, children, parent, hasParent, p, cutoff, emit)
}

func cleanContentsEntries(dir string, children []cleanEntry, parent TargetIdentity, hasParent bool, p *CleanProgress, cutoff int64, emit func(string, CleanResult)) {
	parentOK, checked := cleanEntryBindings(dir, parent, hasParent, children, p, true, IsOpen)
	// A recent companion keeps the entire family, including a stale main.
	recent := func(c cleanEntry) bool {
		return cutoff != 0 && (c.hasIdentity && c.identity.mtime >= cutoff || youngerThan(c.created, cutoff))
	}
	databases := map[string][]cleanEntry{}
	// Callbacks update the caller's report serially. Database families must
	// not race one another; only independent files use the worker pool.
	results := make([]CleanResult, len(children))
	independent := func(c cleanEntry) bool {
		_, db := SQLiteFamilyKey(filepath.Base(c.path))
		return !c.dir && !c.link && !db
	}
	p.CleanParallel(len(children), func(i int) {
		c := children[i]
		if checked[i] && independent(c) && !recent(c) {
			results[i] = cleanFileVerified(c, p)
		}
	})
	for i, c := range children {
		switch {
		case checked[i] && independent(c) && recent(c):
			// Not a candidate yet: the scan excludes it too, so it is not
			// reported as a skipped leftover of the target.
			p.recent.Add(1)
		case checked[i] && independent(c):
			emit(c.path, results[i])
		case p.Cancelled():
			emit(c.path, CleanSkipped)
		case !checked[i]:
			if reason, keep := classifyUncheckedChild(parentOK, c); keep {
				emit(c.path, p.fail(c.path, reason))
			} else {
				emit(c.path, CleanSkipped)
			}
		case c.dir || c.link:
			if !c.identity.Recheck(c.path) {
				emit(c.path, p.fail(c.path, FailChanged))
				continue
			}
			if cutoff == 0 {
				emit(c.path, CleanPath(c.path, p))
				continue
			}
			if c.link {
				emit(c.path, p.ProtectedSkip())
				continue
			}
			// Never use a directory timestamp to authorize deleting its contents.
			cleanContentsBefore(c.path, p, cutoff, emit)
			if !p.Cancelled() && !recent(c) && c.identity.Recheck(c.path) && !IsProtected(c.path) {
				if err := os.Remove(c.path); err != nil && !isDirNotEmpty(err) && !errors.Is(err, os.ErrNotExist) {
					emit(c.path, p.fail(c.path, ioFailReason(err)))
				}
			}
		default:
			key, _ := SQLiteFamilyKey(filepath.Base(c.path))
			databases[key] = append(databases[key], c)
		}
	}
	for _, family := range databases {
		keep := false
		for _, c := range family {
			if recent(c) {
				keep = true
				break
			}
		}
		if keep {
			p.recent.Add(uint64(len(family)))
			continue
		}
		cleanFileFamilyProbing(family, p, IsLiveDatabase, emit)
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
		return cleanPathProbing(path, p, isLiveDatabaseOccupied, IsOpen)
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
	if IsProtected(path) || HasWhitelistEntryUnder(path) {
		return p.ProtectedSkip()
	}
	if p.Cancelled() || IsVirtualPath(path) {
		return CleanSkipped
	}
	if _, err := os.Lstat(path); err != nil {
		return CleanSkipped
	}
	if liveDB(path) {
		return p.fail(path, FailInUse)
	}
	p.Note(path)
	if !p.safeParents(path, false) || p.updateCacheBlocked(path) {
		return p.fail(path, FailUnverified)
	}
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
