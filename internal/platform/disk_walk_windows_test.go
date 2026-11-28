//go:build windows

package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func reconstructSubtreePaths(entries []WindowsSubtreeEntry) map[string]WindowsSubtreeEntry {
	paths := make([]string, len(entries))
	out := make(map[string]WindowsSubtreeEntry, len(entries))
	for i, e := range entries {
		if i == 0 {
			paths[i] = e.Name
		} else {
			paths[i] = filepath.Join(paths[e.Parent], e.Name)
		}
		out[paths[i]] = e
	}
	return out
}

func TestWalkWindowsSubtreeNestedLogicalSizesAndParentOrder(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "alpha", "beta")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(root, "a.bin")
	fileB := filepath.Join(sub, "b.dat")
	if err := os.WriteFile(fileA, make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, make([]byte, 4097), 0o644); err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Date(2025, 6, 15, 12, 30, 0, 0, time.UTC)
	if err := os.Chtimes(fileA, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	res, err := WalkWindowsSubtree(context.Background(), root)
	if err != nil {
		t.Fatalf("WalkWindowsSubtree failed: %v", err)
	}
	if len(res.Incomplete) != 0 {
		t.Fatalf("unexpected incomplete dirs: %v", res.Incomplete)
	}
	if len(res.Entries) != 5 {
		t.Fatalf("entry count = %d, want 5: %+v", len(res.Entries), res.Entries)
	}
	// Verify strict parent-first ordering.
	for i := 1; i < len(res.Entries); i++ {
		if int(res.Entries[i].Parent) >= i {
			t.Fatalf("entry %d (%s) parent %d is not parent-first", i, res.Entries[i].Name, res.Entries[i].Parent)
		}
	}

	byPath := reconstructSubtreePaths(res.Entries)
	rootBase := filepath.Base(root)
	gotA, ok := byPath[filepath.Join(rootBase, "a.bin")]
	if !ok || gotA.IsDir || gotA.Size != 1234 || gotA.Mtime != uint32(fixedTime.Unix()) {
		t.Fatalf("a.bin entry = %+v (ok=%v)", gotA, ok)
	}
	gotB, ok := byPath[filepath.Join(rootBase, "alpha", "beta", "b.dat")]
	if !ok || gotB.IsDir || gotB.Size != 4097 {
		t.Fatalf("b.dat entry = %+v (ok=%v)", gotB, ok)
	}
	gotAlpha, ok := byPath[filepath.Join(rootBase, "alpha")]
	if !ok || !gotAlpha.IsDir || gotAlpha.Size != 0 {
		t.Fatalf("alpha entry = %+v (ok=%v)", gotAlpha, ok)
	}
}

func TestWalkWindowsSubtreeDoesNotFollowJunctionOrSymlink(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "outside-secret.bin")
	if err := os.WriteFile(secret, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "real.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a real NTFS directory junction (works without admin privileges).
	junction := filepath.Join(root, "junc")
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", junction, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}

	res, err := WalkWindowsSubtree(context.Background(), root)
	if err != nil {
		t.Fatalf("WalkWindowsSubtree failed: %v", err)
	}
	if len(res.Incomplete) != 0 {
		t.Fatalf("junction should not be reported incomplete: %v", res.Incomplete)
	}
	for _, e := range res.Entries {
		if strings.EqualFold(e.Name, "outside-secret.bin") {
			t.Fatalf("walker descended through directory junction into %s", outside)
		}
		if strings.EqualFold(e.Name, "junc") && e.Size != 0 {
			t.Fatalf("junction entry size = %d, want 0", e.Size)
		}
	}

	// Passing a junction as the walk root itself must not descend either.
	juncRes, err := WalkWindowsSubtree(context.Background(), junction)
	if err != nil {
		t.Fatalf("WalkWindowsSubtree(junction) failed: %v", err)
	}
	if len(juncRes.Entries) != 1 {
		t.Fatalf("junction root should not descend into target, got %+v", juncRes.Entries)
	}
}

func TestWalkWindowsSubtreeCancelledContext(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := WalkWindowsSubtree(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled walk err = %v, want context.Canceled", err)
	}
}

func TestWalkWindowsSubtreeLockedFileAndPermissionCoverage(t *testing.T) {
	root := t.TempDir()
	lockedPath := filepath.Join(root, "locked.bin")
	if err := os.WriteFile(lockedPath, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	// Hold an exclusive handle (share mode 0) on locked.bin like pagefile.sys.
	wide, err := windows.UTF16PtrFromString(lockedPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(wide, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)

	blockedDir := filepath.Join(root, "denied")
	if err := os.Mkdir(blockedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockedDir, "inside.txt"), []byte("hidden"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Deny Everyone read/list on blockedDir; register restore via t.Cleanup (LIFO
	// runs before t.TempDir cleanup).
	deny := exec.Command("icacls", blockedDir, "/deny", "*S-1-1-0:(R)")
	if out, err := deny.CombinedOutput(); err != nil {
		t.Skipf("icacls /deny unavailable: %v (%s)", err, string(out))
	}
	t.Cleanup(func() {
		_ = exec.Command("icacls", blockedDir, "/remove:d", "*S-1-1-0").Run()
	})

	// Walking the parent must succeed, read locked.bin's logical size from
	// FindNextFile without opening it, and record blockedDir in Incomplete.
	res, err := WalkWindowsSubtree(context.Background(), root)
	if err != nil {
		t.Fatalf("WalkWindowsSubtree(root) failed: %v", err)
	}
	byPath := reconstructSubtreePaths(res.Entries)
	lockedEntry, ok := byPath[filepath.Join(filepath.Base(root), "locked.bin")]
	if !ok || lockedEntry.IsDir || lockedEntry.Size != 2048 {
		t.Fatalf("locked.bin entry = %+v (ok=%v), want size 2048", lockedEntry, ok)
	}
	foundIncomplete := false
	for _, p := range res.Incomplete {
		if strings.EqualFold(filepath.Clean(p), filepath.Clean(blockedDir)) {
			foundIncomplete = true
		}
	}
	if !foundIncomplete {
		t.Fatalf("Incomplete = %v, want %q", res.Incomplete, blockedDir)
	}

	// Walking blockedDir directly as root must propagate os.ErrPermission.
	if _, err := WalkWindowsSubtree(context.Background(), blockedDir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("WalkWindowsSubtree(blockedDir) err = %v, want os.ErrPermission", err)
	}
}

func TestUSNOpenFileByIDResolvesRealTempFile(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "probe.txt")
	if err := os.WriteFile(filePath, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Read the file's 64-bit NTFS file index (low 48 bits + sequence where present).
	wide, err := windows.UTF16PtrFromString(filePath)
	if err != nil {
		t.Fatal(err)
	}
	fh, err := windows.CreateFile(
		wide,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(fh, &info)
	windows.CloseHandle(fh)
	if err != nil {
		t.Fatal(err)
	}
	frn := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)

	vol := VolumeFromMountPoint(filepath.VolumeName(filePath) + `\`)
	mount := usnNormalizeMount(vol.Mount)
	hint, err := openUSNHintHandle(mount)
	if err != nil {
		t.Fatalf("openUSNHintHandle(%q) failed: %v", mount, err)
	}
	defer windows.CloseHandle(hint)

	resolver := newUSNFRNResolver(hint, mount)
	resolved, err := resolver.resolve(frn)
	if err != nil {
		t.Fatalf("resolveFRN(%#x): %v", frn, err)
	}
	// Resolve canonical long names on both sides to avoid 8.3 short-name mismatch (P79).
	wantCanon, ok1 := CanonicalAppPath(filePath)
	gotCanon, ok2 := CanonicalAppPath(resolved)
	if !ok1 || !ok2 || !strings.EqualFold(gotCanon, wantCanon) {
		t.Fatalf("resolved = %q (canon %q, ok=%v), want %q (canon %q, ok=%v)", resolved, gotCanon, ok2, filePath, wantCanon, ok1)
	}
	// Verify memoized hit and root FRN resolution.
	if resolved2, err := resolver.resolve(frn); err != nil || resolved2 != resolved {
		t.Fatalf("memoized resolve = (%q, %v), want (%q, nil)", resolved2, err, resolved)
	}
	if rootPath, err := resolver.resolve(MFTRootRecord); err != nil || !strings.EqualFold(rootPath, mount) {
		t.Fatalf("root FRN resolve = (%q, %v), want (%q, nil)", rootPath, err, mount)
	}
}

func TestFileHasCrossDirHardLinks(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "a")
	dirB := filepath.Join(root, "b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	single := filepath.Join(dirA, "single.bin")
	if err := os.WriteFile(single, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if cross, known := FileHasCrossDirHardLinks(single); cross || !known {
		t.Fatalf("single-link file = (%v, %v), want (false, true)", cross, known)
	}
	if cross, known := FileHasCrossDirHardLinks(filepath.Join(dirA, "missing.bin")); cross || !known {
		t.Fatalf("missing file = (%v, %v), want (false, true)", cross, known)
	}

	sameDir := filepath.Join(dirA, "same-dir-link.bin")
	if err := os.Link(single, sameDir); err != nil {
		t.Skipf("os.Link unavailable: %v", err)
	}
	if cross, known := FileHasCrossDirHardLinks(single); cross || !known {
		t.Fatalf("same-dir hard link = (%v, %v), want (false, true)", cross, known)
	}

	crossDir := filepath.Join(dirB, "cross-dir-link.bin")
	if err := os.Link(single, crossDir); err != nil {
		t.Fatal(err)
	}
	if cross, known := FileHasCrossDirHardLinks(single); !cross || !known {
		t.Fatalf("cross-dir hard link = (%v, %v), want (true, true)", cross, known)
	}
}
