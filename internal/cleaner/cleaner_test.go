package cleaner

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCleanContentsKeepsRootAndAccountsAllocatedBytes(t *testing.T) {
	root := t.TempDir()
	var expected uint64
	for _, name := range []string{"first", "nested/second"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat(name, 731)), 0600); err != nil {
			t.Fatal(err)
		}
		md, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			expected += uint64(md.Size())
		} else {
			stat := reflect.Indirect(reflect.ValueOf(md.Sys()))
			expected += uint64(stat.FieldByName("Blocks").Int()) * 512
		}
	}
	p := NewCleanProgress(2, expected)
	var okCount, failCount uint
	CleanDirContents(root, p, func(_ CleanFailure, res CleanResult) {
		switch res {
		case CleanOK:
			okCount++
		case CleanFailed:
			failCount++
		}
	})
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 || failCount != 0 || okCount != 2 {
		t.Fatalf("root contents: %v, %v; ok=%d fail=%d", entries, err, okCount, failCount)
	}
	s := p.Snapshot()
	if s.Files != 2 || s.Bytes != expected || s.Failed != 0 || s.Ratio() != 1 {
		t.Fatalf("accounting=%+v expected bytes=%d", s, expected)
	}
}

func TestCleanerRecursiveWhitelistAndCancellation(t *testing.T) {
	old := CurrentWhitelist()
	defer ReloadWhitelist(old)
	root := t.TempDir()
	keep := filepath.Join(root, "nested", "keep")
	if err := os.MkdirAll(filepath.Dir(keep), 0700); err != nil {
		t.Fatal(err)
	}
	identityWrite(t, keep, "protected")
	identityWrite(t, filepath.Join(root, "remove"), "remove")
	ReloadWhitelist([]string{keep})
	p := &CleanProgress{}
	if result := CleanPath(root, p); result != CleanFailed {
		t.Fatalf("nonempty protected subtree result=%v", result)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("whitelist lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "remove")); !os.IsNotExist(err) {
		t.Fatalf("unprotected sibling was not removed: %v", err)
	}
	p.RequestCancel()
	if got := CleanPath(keep, p); got != CleanSkipped {
		t.Fatalf("cancelled result=%v", got)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal(err)
	}
}

func TestCleanerNeverTraversesLinks(t *testing.T) {
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	identityWrite(t, sentinel, "must survive")
	root := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	var failCount uint
	CleanDirContents(root, &CleanProgress{}, func(_ CleanFailure, res CleanResult) {
		if res == CleanFailed {
			failCount++
		}
	})
	if failCount > 0 {
		t.Fatalf("unlink failed: %d", failCount)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link remains: %v", err)
	}
	if content, err := os.ReadFile(sentinel); err != nil || string(content) != "must survive" {
		t.Fatalf("link target changed: %q %v", content, err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	failCount = 0
	CleanDirContents(link, &CleanProgress{}, func(_ CleanFailure, res CleanResult) {
		if res == CleanFailed {
			failCount++
		}
	})
	if failCount != 1 {
		t.Fatalf("linked contents root accepted: fail=%d", failCount)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatal(err)
	}
}

func TestCleanerRetainsNestedLiveSQLiteFamily(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "nested", "Cache.db")
	if err := os.Mkdir(filepath.Dir(db), 0700); err != nil {
		t.Fatal(err)
	}
	identityWrite(t, db, "main")
	identityWrite(t, db+"-wal", "journal")
	identityWrite(t, filepath.Join(root, "ordinary"), "disposable")
	p := &CleanProgress{}
	if got := CleanPath(root, p); got != CleanFailed {
		t.Fatalf("live nested family result=%v", got)
	}
	for _, path := range []string{db, db + "-wal"} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("live member lost: %s %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "ordinary")); !os.IsNotExist(err) {
		t.Fatalf("ordinary sibling remains: %v", err)
	}
}

func TestRecycleFailureNeverDeletesAndSuccessNeverFreesBytes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "keep")
	identityWrite(t, path, "original")
	p := &CleanProgress{}
	if got := recyclePathWith(path, p, func(string) error { return errors.New("denied") }); got != CleanFailed {
		t.Fatalf("error result=%v", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("trash failure permanently deleted file")
	}
	if got := recyclePathWith(path, p, func(string) error { return nil }); got != CleanFailed {
		t.Fatalf("false success accepted: %v", got)
	}
	if got := recyclePathWith(path, p, func(path string) error { return os.Rename(path, path+".trashed") }); got != CleanOK {
		t.Fatalf("real move failed: %v", got)
	}
	if s := p.Snapshot(); s.Bytes != 0 || s.Files != 1 {
		t.Fatalf("recycled bytes counted as released: %+v", s)
	}
}

func TestCleanerStaleDatabaseRequiresKnownVacancy(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "Cache.db")
	identityWrite(t, db, "main")
	identityWrite(t, db+"-wal", "journal")
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range []string{db, db + "-wal", root} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	open, known := IsOpen(root)
	p := &CleanProgress{}
	got := CleanPath(root, p)
	if !known || open {
		if got != CleanFailed {
			t.Fatalf("unconfirmed vacancy authorized deletion: %v", got)
		}
		for _, path := range []string{db, db + "-wal"} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("unconfirmed family changed: %v", err)
			}
		}
		t.Logf("safe refusal: occupancy open=%v known=%v; successful stale-family disposal requires a known-clear host", open, known)
		return
	}
	if got != CleanOK {
		t.Fatalf("stale confirmed-vacant family refused: %v; reasons=%v", got, p.reasons)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("stale family remains: %v", err)
	}
}

func TestCleanProgressReportsInUseAndUnverifiedAsSkipped(t *testing.T) {
	p := NewCleanProgress(3, 0)
	p.fail("/fixture/busy", FailInUse)
	p.fail("/fixture/unknown", FailUnverified)
	p.fail("/fixture/denied", FailAccessDenied)
	s := p.Snapshot()
	if s.Failed != 3 || s.Ignored != 2 {
		t.Fatalf("failed=%d ignored=%d; want failed=3 ignored=2", s.Failed, s.Ignored)
	}
	p.fail("/fixture/changed", FailChanged)
	if s := p.Snapshot(); s.Failed != 4 || s.Ignored != 2 {
		t.Fatalf("changed failure was counted as skipped: %+v", s)
	}
}

func TestMetadataErrorKeepsDatabaseFamilyButCleansIndependentFiles(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"free.tmp", "locked.tmp", "cache.db", "cache.db-wal"} {
		identityWrite(t, filepath.Join(root, name), "bytes")
	}
	p := NewCleanProgress(4, 0)
	children, parent, ok, err := enumerateCleanEntries(root, p)
	if err != nil || !ok {
		t.Fatal(err)
	}
	for i, c := range children {
		switch filepath.Base(c.path) {
		case "cache.db-wal", "locked.tmp":
			children[i] = cleanEntry{path: c.path, metadataErr: os.ErrPermission}
		}
	}
	seen := map[string]CleanResult{}
	cleanContentsEntries(root, children, parent, ok, p, 0, func(path string, r CleanResult) { seen[filepath.Base(path)] = r })
	if len(seen) != 4 || seen["free.tmp"] != CleanOK || p.Snapshot().Files != 1 {
		t.Fatalf("results: %v", seen)
	}
	for _, name := range []string{"locked.tmp", "cache.db", "cache.db-wal"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil || seen[name] != CleanFailed {
			t.Fatalf("%s: %v %v", name, err, seen)
		}
	}
	if p.Reasons()[filepath.Join(root, "locked.tmp")] != FailAccessDenied {
		t.Fatal(p.Reasons())
	}
}

func TestRecycleTreeCannotMoveWhitelistedDescendant(t *testing.T) {
	old := CurrentWhitelist()
	defer ReloadWhitelist(old)
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	identityWrite(t, keep, "data")
	ReloadWhitelist([]string{keep})
	if got := RecyclePathWith(root, &CleanProgress{}, func(string) error { t.Fatal("moved protected descendant"); return nil }); got != CleanSkipped {
		t.Fatal(got)
	}
}

func TestUnixVerifiedRemovalRejectsReplacedInode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix identity")
	}
	path := filepath.Join(t.TempDir(), "leaf")
	identityWrite(t, path, "old")
	id := identityCapture(t, path)
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	identityWrite(t, path, "new")
	stamp := time.Unix(id.mtime, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if id.removeVerified(path) == nil {
		t.Fatal("deleted replacement")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
		t.Fatal(err)
	}
}

func TestSharedContentsKeepExtensionlessDatabaseAndIndependentCleanup(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"Cookies", "Cookies-wal", "free.tmp"} {
		identityWrite(t, filepath.Join(root, name), "data")
	}
	p := NewCleanProgress(3, 0)
	CleanDirContents(root, p, nil)
	for _, name := range []string{"Cookies", "Cookies-wal"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if p.Snapshot().Files != 1 {
		t.Fatal(p.Snapshot())
	}
}

func TestTempAgeAppliesToLeavesAndSQLiteFamilies(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-24 * time.Hour)
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	for name, stamp := range map[string]time.Time{"old": cutoff.Add(-time.Hour), "boundary": cutoff, "nested/new": now, "nested/old": cutoff.Add(-time.Hour), "state.db": cutoff.Add(-time.Hour), "state.db-wal": now} {
		path := filepath.Join(root, name)
		identityWrite(t, path, "fixture")
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		setCreationTime(t, path, stamp)
	}
	setCreationTime(t, nested, cutoff.Add(-time.Hour))
	p := NewCleanProgress(6, 0)
	cleanContentsBefore(root, p, cutoff.Unix(), func(string, CleanResult) {})
	for _, name := range []string{"old", "nested/old"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{"boundary", "nested/new", "state.db", "state.db-wal"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(name, err)
		}
	}
	if p.Files.Load() != 2 {
		t.Fatal(p.Snapshot())
	}
}

func TestUpdateActivityQueriedOnceAndReasonCountsExcludeParents(t *testing.T) {
	p := new(CleanProgress)
	var calls int
	for i := 0; i < 5; i++ {
		if p.updateAvailable(func() bool { calls++; return false }) {
			t.Fatal("unsafe update state cached as idle")
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	p.fail("busy", FailInUse)
	p.failParent("parent", []string{"busy"})
	p.fail("changed", FailChanged)
	p.fail("unknown", FailUnverified)
	p.ProtectedSkip()
	p.NoteBudgetExceeded()
	if got := p.ReasonSummary(); got != "Unverified=1 InUse=1 Changed=1 Protected=1 Recent=0 AccessDenied=0 BudgetExceeded=1" {
		t.Fatal(got)
	}
}

func TestContentsDeletesCompanionBeforeMain(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "cache.db")
	for _, path := range []string{db, db + "-wal"} {
		identityWrite(t, path, "test")
	}
	p := new(CleanProgress)
	items, _, _, err := enumerateCleanEntries(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	cleanFileFamilyProbing(items, p, func(string) bool { return false }, func(path string, result CleanResult) {
		if result != CleanOK {
			t.Fatal(path, result)
		}
		order = append(order, path)
	})
	if !reflect.DeepEqual(order, []string{db + "-wal", db}) {
		t.Fatal(order)
	}
}
