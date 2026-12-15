//go:build windows

package diskindex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func TestWindowsDiskIndexAdaptUSNChanges(t *testing.T) {
	if got := adaptUSNChanges(nil); got != nil {
		t.Fatalf("adaptUSNChanges(nil) = %+v, want nil", got)
	}

	t.Run("normal-changes", func(t *testing.T) {
		in := &platform.USNChanges{
			Paths:         []string{`C:\work\a.txt`, `C:\work\b.txt`},
			MustRescan:    []string{`C:\work\sub`},
			JournalID:     0x01DB000012345678,
			NextUSN:       4200,
			RawEventCount: 19,
		}
		got := adaptUSNChanges(in)
		if got == nil {
			t.Fatal("adaptUSNChanges returned nil")
		}
		if !slices.Equal(got.Paths, in.Paths) || !slices.Equal(got.MustRescan, in.MustRescan) {
			t.Fatalf("paths mismatch: got %+v, want %+v", got, in)
		}
		wantWM := IndexWatermark{Position: 4200, Identity: 0x01DB000012345678}
		if got.Watermark != wantWM {
			t.Fatalf("watermark = %+v, want %+v", got.Watermark, wantWM)
		}
		if got.RequiresFullScan || got.FullScanReason != "" || got.RawEventCount != 19 || got.Incomplete {
			t.Fatalf("unexpected flags: %+v", got)
		}
	})

	t.Run("journal-id-changed", func(t *testing.T) {
		in := &platform.USNChanges{
			JournalID:        0x2222,
			NextUSN:          50,
			RequiresFullScan: true,
			FullScanReason:   "JournalIdChanged",
		}
		got := adaptUSNChanges(in)
		if !got.RequiresFullScan || got.FullScanReason != "JournalIdChanged" {
			t.Fatalf("expected JournalIdChanged full scan, got %+v", got)
		}
		if got.Watermark != (IndexWatermark{Position: 50, Identity: 0x2222}) {
			t.Fatalf("watermark = %+v", got.Watermark)
		}
	})

	t.Run("journal-wrapped", func(t *testing.T) {
		in := &platform.USNChanges{
			JournalID:        0x1111,
			NextUSN:          9000,
			RequiresFullScan: true,
			FullScanReason:   "JournalWrapped",
			RawEventCount:    3,
		}
		got := adaptUSNChanges(in)
		if !got.RequiresFullScan || got.FullScanReason != "JournalWrapped" || got.RawEventCount != 3 {
			t.Fatalf("expected JournalWrapped full scan, got %+v", got)
		}
	})

	t.Run("incomplete-batch", func(t *testing.T) {
		in := &platform.USNChanges{
			Paths:         []string{`C:\work\partial.bin`},
			JournalID:     0x3333,
			NextUSN:       150,
			RawEventCount: 5,
			Incomplete:    true,
		}
		got := adaptUSNChanges(in)
		if !got.Incomplete || got.RequiresFullScan || got.Watermark.Position != 150 || got.Watermark.Identity != 0x3333 {
			t.Fatalf("incomplete batch not preserved: %+v", got)
		}
	})

	t.Run("negative-usn-fails-closed", func(t *testing.T) {
		in := &platform.USNChanges{
			JournalID: 0x4444,
			NextUSN:   -1,
		}
		got := adaptUSNChanges(in)
		if !got.RequiresFullScan || got.Watermark.Position != 0 {
			t.Fatalf("negative USN must force full scan with zero position, got %+v", got)
		}
	})
}

func TestWindowsDiskIndexMapSourceErr(t *testing.T) {
	if got := mapWindowsSourceErr(nil); got != nil {
		t.Fatalf("mapWindowsSourceErr(nil) = %v, want nil", got)
	}

	unavailableCases := []struct {
		name string
		err  error
	}{
		{"usn-unavailable", platform.ErrUSNUnavailable},
		{"wrapped-usn-unavailable", fmt.Errorf("query: %w", platform.ErrUSNUnavailable)},
		{"mft-unsupported", platform.ErrMFTUnsupported},
		{"os-permission", os.ErrPermission},
		{"access-denied", windows.ERROR_ACCESS_DENIED},
		{"wrapped-access-denied", &os.PathError{Op: "open", Path: `\\.\C:`, Err: windows.ERROR_ACCESS_DENIED}},
		{"privilege-not-held", windows.ERROR_PRIVILEGE_NOT_HELD},
		{"invalid-function", windows.ERROR_INVALID_FUNCTION},
		{"not-supported", windows.ERROR_NOT_SUPPORTED},
		{"unrecognized-volume", windows.ERROR_UNRECOGNIZED_VOLUME},
		{"already-unavailable", fmt.Errorf("%w: cached", ErrSourceUnavailable)},
	}
	for _, tc := range unavailableCases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapWindowsSourceErr(tc.err)
			if !errors.Is(mapped, ErrSourceUnavailable) {
				t.Fatalf("mapWindowsSourceErr(%v) = %v, want ErrSourceUnavailable", tc.err, mapped)
			}
			if !errors.Is(mapped, tc.err) {
				t.Fatalf("mapWindowsSourceErr(%v) lost original cause: %v", tc.err, mapped)
			}
		})
	}

	journalCases := []struct {
		name string
		err  error
	}{
		{"usn-journal-inactive", platform.ErrUSNJournalInactive},
		{"wrapped-usn-journal-inactive", fmt.Errorf("query: %w", platform.ErrUSNJournalInactive)},
		{"journal-not-active", windows.ERROR_JOURNAL_NOT_ACTIVE},
		{"journal-delete-in-progress", windows.ERROR_JOURNAL_DELETE_IN_PROGRESS},
	}
	for _, tc := range journalCases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapWindowsSourceErr(tc.err)
			if !errors.Is(mapped, ErrJournalUnavailable) {
				t.Fatalf("mapWindowsSourceErr(%v) = %v, want ErrJournalUnavailable", tc.err, mapped)
			}
			if errors.Is(mapped, ErrSourceUnavailable) {
				t.Fatalf("journal inactive error %v must not map to ErrSourceUnavailable: %v", tc.err, mapped)
			}
			if !errors.Is(mapped, tc.err) {
				t.Fatalf("mapWindowsSourceErr(%v) lost original cause: %v", tc.err, mapped)
			}
		})
	}

	ordinaryCases := []struct {
		name string
		err  error
	}{
		{"context-canceled", context.Canceled},
		{"deadline-exceeded", context.DeadlineExceeded},
		{"mft-corrupt", platform.ErrMFTCorrupt},
		{"usn-malformed", platform.ErrUSNMalformed},
		{"not-exist", os.ErrNotExist},
		{"generic-io", errors.New("transient disk read error")},
	}
	for _, tc := range ordinaryCases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapWindowsSourceErr(tc.err)
			if errors.Is(mapped, ErrSourceUnavailable) {
				t.Fatalf("ordinary error %v was misclassified as ErrSourceUnavailable: %v", tc.err, mapped)
			}
			if !errors.Is(mapped, tc.err) {
				t.Fatalf("ordinary error %v was altered: %v", tc.err, mapped)
			}
		})
	}
}

func TestWindowsDiskIndexCanonicalAndIgnoredPath(t *testing.T) {
	var src nativeWindowsDiskIndexSource
	if got := src.CanonicalPath(`C:\Users\demo\..\work\file.txt`); got != `C:\Users\work\file.txt` {
		t.Fatalf("CanonicalPath = %q, want %q", got, `C:\Users\work\file.txt`)
	}

	mount := `C:\`
	ignored := []string{
		`C:\$MFT`,
		`c:\$mftmirr`,
		`C:\$LogFile`,
		`C:\$Extend\$UsnJrnl`,
		`C:\$UsnJrnl`,
		`C:\pagefile.sys`,
		`C:\hiberfil.sys`,
		`C:\System Volume Information\tracking.log`,
		`D:\other-volume\file.txt`,
	}
	for _, p := range ignored {
		if !src.IgnoredPath(p, mount) {
			t.Errorf("IgnoredPath(%q, %q) = false, want true", p, mount)
		}
	}

	kept := []string{
		`C:\`,
		`C:\Users\demo\notes.txt`,
		`C:\Users\demo\$MFT`,
		`C:\Users\demo\pagefile.sys`,
	}
	for _, p := range kept {
		if src.IgnoredPath(p, mount) {
			t.Errorf("IgnoredPath(%q, %q) = true, want false", p, mount)
		}
	}
}

func TestWindowsDiskIndexSubtreeScan(t *testing.T) {
	ctx := context.Background()
	var src nativeWindowsDiskIndexSource

	root := t.TempDir()
	nested := filepath.Join(root, "alpha", "beta")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(root, "a.bin")
	fileB := filepath.Join(nested, "b.dat")
	if err := os.WriteFile(fileA, make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, make([]byte, 4097), 0o644); err != nil {
		t.Fatal(err)
	}

	scan, err := src.Scan(ctx, VolumeFromMountPoint(root), true)
	if err != nil {
		t.Fatalf("Scan(few=true) failed: %v", err)
	}
	if scan.Tree == nil || !scan.Tree.ntfs {
		t.Fatalf("expected non-nil tree with ntfs=true, got %+v", scan.Tree)
	}
	if scan.FileCount != 2 || scan.DirCount != 3 {
		t.Fatalf("counts = (%d files, %d dirs), want (2, 3)", scan.FileCount, scan.DirCount)
	}
	if scan.TotalSize != 1234+4097 || scan.UniqueSize != 1234+4097 || scan.UniqueFiles != 2 {
		t.Fatalf("totals mismatch: %+v", scan)
	}
	if idx, ok := scan.Tree.FindNodeByPath(fileB); !ok || scan.Tree.SizeOf(idx) != 4097 {
		t.Fatalf("nested file lookup failed: idx=%d ok=%v", idx, ok)
	}

	t.Run("unreadable-nested-dir-and-root-permission-p102", func(t *testing.T) {
		blockedDir := filepath.Join(root, "denied-sub")
		if err := os.Mkdir(blockedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blockedDir, "secret.txt"), []byte("hidden"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", blockedDir, "/deny", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
			t.Skipf("icacls /deny unavailable: %v (%s)", err, string(out))
		}
		t.Cleanup(func() {
			_ = exec.Command("icacls", blockedDir, "/remove:d", "*S-1-1-0").Run()
		})

		parentScan, err := src.Scan(ctx, VolumeFromMountPoint(root), true)
		if err != nil {
			t.Fatalf("Scan(root, few=true) with unreadable child failed: %v", err)
		}
		if !parentScan.Tree.ntfs {
			t.Fatal("subtree scan must mark tree.ntfs = true")
		}
		blocked := parentScan.Tree.BlockedSubtrees()
		foundBlocked := false
		for _, p := range blocked {
			if strings.EqualFold(filepath.Clean(p), filepath.Clean(blockedDir)) {
				foundBlocked = true
			}
		}
		if !foundBlocked {
			t.Fatalf("BlockedSubtrees = %v, want %q", blocked, blockedDir)
		}
		if parentScan.Tree.CoversSubtree(blockedDir) {
			t.Fatalf("CoversSubtree(%q) = true, want false", blockedDir)
		}

		// Walking the unreadable directory itself as root must propagate
		// os.ErrPermission directly (NOT ErrSourceUnavailable) per P102.
		_, rootErr := src.Scan(ctx, VolumeFromMountPoint(blockedDir), true)
		if !errors.Is(rootErr, os.ErrPermission) {
			t.Fatalf("Scan(blockedDir, few=true) err = %v, want os.ErrPermission", rootErr)
		}
		if errors.Is(rootErr, ErrSourceUnavailable) {
			t.Fatalf("Scan(blockedDir, few=true) must NOT wrap ErrSourceUnavailable: %v", rootErr)
		}
	})

	t.Run("empty-and-cancelled-builder", func(t *testing.T) {
		if _, err := buildWindowsSubtreeScanResult(ctx, VolumeFromMountPoint(root), platform.WindowsSubtreeResult{}, time.Now()); !errors.Is(err, ErrDiskIndexCorrupt) {
			t.Fatalf("empty entries err = %v, want ErrDiskIndexCorrupt", err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := buildWindowsSubtreeScanResult(cancelled, VolumeFromMountPoint(root), platform.WindowsSubtreeResult{
			Entries: []platform.WindowsSubtreeEntry{{Name: "root", IsDir: true}},
		}, time.Now()); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled builder err = %v, want context.Canceled", err)
		}
	})
}

type windowsUSNSimSource struct {
	nativeWindowsDiskIndexSource

	mu          sync.Mutex
	journalInfo platform.USNJournalInfo
	currentErr  error
	usnChanges  *platform.USNChanges
	changesErr  error
	forbidFull  bool
	fullScans   int
	subScans    int
	onFullScan  func() // optional hook to update simulated journal head on full scan
}

func (s *windowsUSNSimSource) Current(volume VolumeID) (IndexWatermark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.currentErr != nil {
		return IndexWatermark{}, mapWindowsSourceErr(s.currentErr)
	}
	return IndexWatermark{
		Position: uint64(s.journalInfo.NextUSN),
		Identity: s.journalInfo.JournalID,
	}, nil
}

func (s *windowsUSNSimSource) Changes(_ context.Context, _ string, _ IndexWatermark, _ string) (*IndexChanges, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changesErr != nil {
		return nil, mapWindowsSourceErr(s.changesErr)
	}
	if s.usnChanges == nil {
		return &IndexChanges{
			Watermark: IndexWatermark{
				Position: uint64(s.journalInfo.NextUSN),
				Identity: s.journalInfo.JournalID,
			},
		}, nil
	}
	cp := *s.usnChanges
	return adaptUSNChanges(&cp), nil
}

func (s *windowsUSNSimSource) Scan(ctx context.Context, volume VolumeID, few bool) (ScanResult, error) {
	if few {
		s.mu.Lock()
		s.subScans++
		s.mu.Unlock()
		return s.nativeWindowsDiskIndexSource.Scan(ctx, volume, true)
	}

	s.mu.Lock()
	forbid := s.forbidFull
	hook := s.onFullScan
	s.fullScans++
	s.mu.Unlock()
	if forbid {
		return ScanResult{}, errors.New("unexpected full rebuild")
	}
	if hook != nil {
		hook()
	}

	// Build a full NTFS-like snapshot from the temp directory plus a synthetic
	// root-level $MFT record so we verify NTFS metadata hiding across save/reload.
	started := time.Now()
	raw, err := platform.WalkWindowsSubtree(ctx, volume.Mount)
	if err != nil {
		return ScanResult{}, err
	}
	raw.Entries = append(raw.Entries, platform.WindowsSubtreeEntry{
		Parent: 0,
		Name:   "$MFT",
		IsDir:  false,
		Size:   1024 * 1024,
	})
	return buildWindowsSubtreeScanResult(ctx, volume, raw, started)
}

func TestWindowsDiskIndexEndToEndUSNFlow(t *testing.T) {
	ctx := context.Background()
	volRoot := t.TempDir()
	cacheDir := t.TempDir()

	keepFile := filepath.Join(volRoot, "keep.bin")
	writeTestFile(t, keepFile, 1000)
	existingDir := filepath.Join(volRoot, "docs")
	writeTestFile(t, filepath.Join(existingDir, "readme.txt"), 500)

	vol := VolumeFromMountPoint(volRoot)
	cache, err := NewDiskIndexCache(cacheDir)
	if err != nil {
		t.Fatal(err)
	}

	source := &windowsUSNSimSource{
		journalInfo: platform.USNJournalInfo{
			JournalID: 0x1111,
			NextUSN:   100,
		},
	}

	// 1. Initial full scan -> persist -> reload and verify tree.ntfs hides $MFT.
	owner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() {
		owner.Close()
		_ = owner.Flush(context.Background())
	}()

	initial, err := owner.Load(ctx, vol)
	if err != nil || initial.Stale || !initial.Tree.ntfs {
		t.Fatalf("initial full Load failed: %+v err=%v", initial, err)
	}
	assertHidesMFT(t, initial.Tree)
	if err := owner.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	reloadedOwner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() {
		reloadedOwner.Close()
		_ = reloadedOwner.Flush(context.Background())
	}()
	cachedSnap, err := reloadedOwner.Cached(ctx, vol)
	if err != nil {
		t.Fatalf("Cached reload failed: %v", err)
	}
	if !cachedSnap.Tree.ntfs {
		t.Fatal("reloaded tree lost ntfs=true flag")
	}
	assertHidesMFT(t, cachedSnap.Tree)

	// 2. Incremental USN replay (Paths + MustRescan backed by real WalkWindowsSubtree).
	addedFile := filepath.Join(volRoot, "added.bin")
	writeTestFile(t, addedFile, 2048)
	writeTestFile(t, keepFile, 1500) // modified size
	newSubDir := filepath.Join(volRoot, "fresh")
	newNestedFile := filepath.Join(newSubDir, "deep", "item.bin")
	writeTestFile(t, newNestedFile, 3333)

	source.mu.Lock()
	source.forbidFull = true
	source.journalInfo = platform.USNJournalInfo{JournalID: 0x1111, NextUSN: 250}
	source.usnChanges = &platform.USNChanges{
		Paths: []string{
			addedFile,
			keepFile,
			filepath.Join(volRoot, "$MFT"), // root NTFS meta must be ignored
		},
		MustRescan:    []string{newSubDir},
		JournalID:     0x1111,
		NextUSN:       250,
		RawEventCount: 4,
	}
	source.mu.Unlock()

	replayed, err := reloadedOwner.Load(ctx, vol)
	if err != nil || replayed.Stale {
		t.Fatalf("incremental USN replay failed: %+v err=%v", replayed, err)
	}
	source.mu.Lock()
	fullCount, subCount := source.fullScans, source.subScans
	source.mu.Unlock()
	if fullCount != 1 {
		t.Fatalf("fullScans = %d, want 1 (incremental replay must not rebuild)", fullCount)
	}
	if subCount < 1 {
		t.Fatalf("subScans = %d, want >= 1 (MustRescan must invoke WalkWindowsSubtree)", subCount)
	}
	if !replayed.Tree.ntfs {
		t.Fatal("replayed tree lost ntfs=true")
	}
	for _, want := range []struct {
		path string
		size uint64
	}{
		{addedFile, 2048},
		{keepFile, 1500},
		{newNestedFile, 3333},
	} {
		idx, ok := replayed.Tree.FindNodeByPath(want.path)
		if !ok {
			t.Fatalf("replayed tree missing %q", want.path)
		}
		if gotSize := replayed.Tree.SizeOf(idx); gotSize != want.size {
			t.Fatalf("size of %q = %d, want %d", want.path, gotSize, want.size)
		}
	}
	if err := reloadedOwner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	afterReplay, err := cache.Load(vol)
	if err != nil || afterReplay.Watermark() != (IndexWatermark{Position: 250, Identity: 0x1111}) || !afterReplay.Scan.Tree.ntfs {
		t.Fatalf("persisted replay state wrong: %+v err=%v", afterReplay, err)
	}

	// 3. JournalIdChanged (Identity=0x2222, Position=50 < 250) -> full rebuild & save succeeds.
	source.mu.Lock()
	source.forbidFull = false
	source.journalInfo = platform.USNJournalInfo{JournalID: 0x2222, NextUSN: 50}
	source.usnChanges = &platform.USNChanges{
		JournalID:        0x2222,
		NextUSN:          50,
		RequiresFullScan: true,
		FullScanReason:   "JournalIdChanged",
	}
	source.mu.Unlock()

	rebuilt, err := reloadedOwner.Load(ctx, vol)
	if err != nil || rebuilt.Stale {
		t.Fatalf("JournalIdChanged rebuild failed: %+v err=%v", rebuilt, err)
	}
	source.mu.Lock()
	fullCount = source.fullScans
	source.mu.Unlock()
	if fullCount != 2 {
		t.Fatalf("fullScans = %d, want 2 after JournalIdChanged", fullCount)
	}
	if err := reloadedOwner.Flush(ctx); err != nil {
		t.Fatalf("Flush after JournalIdChanged (Position 50 < 250) failed: %v", err)
	}
	afterRebuild, err := cache.Load(vol)
	if err != nil || afterRebuild.Watermark() != (IndexWatermark{Position: 50, Identity: 0x2222}) || !afterRebuild.Scan.Tree.ntfs {
		t.Fatalf("persisted rebuild state wrong: %+v err=%v", afterRebuild, err)
	}
	assertHidesMFT(t, afterRebuild.Scan.Tree)

	// 4. ErrSourceUnavailable -> returns Stale: true snapshot without mutating cache.
	basePath, deltaPath := cache.Paths(vol)
	baseBefore, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("read base cache before unavailable: %v", err)
	}
	_, deltaExistsBefore := os.Stat(deltaPath)

	source.mu.Lock()
	source.currentErr = platform.ErrUSNUnavailable
	source.changesErr = windows.ERROR_ACCESS_DENIED
	source.mu.Unlock()

	prevPeek := reloadedOwner.Peek(vol)
	if prevPeek == nil || prevPeek.Stale {
		t.Fatalf("expected fresh warm Peek before ErrSourceUnavailable: %+v", prevPeek)
	}
	staleWarm, err := reloadedOwner.Load(ctx, vol)
	if err != nil {
		t.Fatalf("warm Load under ErrSourceUnavailable failed: %v", err)
	}
	if !staleWarm.Stale || !staleWarm.Tree.ntfs {
		t.Fatalf("warm stale fallback wrong: Stale=%v ntfs=%v", staleWarm.Stale, staleWarm.Tree.ntfs)
	}
	if prevPeek.Stale {
		t.Fatalf("previous shared ScanResult was mutated in place: %+v", prevPeek)
	}
	if peek := reloadedOwner.Peek(vol); peek == nil || !peek.Stale || peek == prevPeek {
		t.Fatalf("Peek did not publish a fresh Stale=true snapshot copy: %+v", peek)
	}

	// Cold owner with only disk cache under access denied also returns Stale: true.
	coldOwner := NewDiskIndexWithCache(ctx, cache, source)
	defer func() {
		coldOwner.Close()
		_ = coldOwner.Flush(context.Background())
	}()
	staleCold, err := coldOwner.Load(ctx, vol)
	if err != nil {
		t.Fatalf("cold Load under ErrSourceUnavailable failed: %v", err)
	}
	if !staleCold.Stale || !staleCold.Tree.ntfs {
		t.Fatalf("cold stale fallback wrong: Stale=%v ntfs=%v", staleCold.Stale, staleCold.Tree.ntfs)
	}
	if err := reloadedOwner.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := coldOwner.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	baseAfter, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("read base cache after unavailable: %v", err)
	}
	if !bytes.Equal(baseBefore, baseAfter) {
		t.Fatal("ErrSourceUnavailable mutated the base cache file")
	}
	_, deltaExistsAfter := os.Stat(deltaPath)
	if (deltaExistsBefore == nil) != (deltaExistsAfter == nil) {
		t.Fatalf("ErrSourceUnavailable changed delta presence: before=%v after=%v", deltaExistsBefore, deltaExistsAfter)
	}
}

func assertHidesMFT(t *testing.T, tree *SizeTree) {
	t.Helper()
	for _, child := range tree.Children(0) {
		if strings.EqualFold(child.Name, "$MFT") {
			t.Fatalf("Children(0) leaked hidden NTFS metadata entry %q", child.Name)
		}
	}
	for _, hit := range tree.Search("$MFT", 10) {
		if strings.EqualFold(hit.Name, "$MFT") {
			t.Fatalf("Search leaked hidden NTFS metadata entry %q", hit.Name)
		}
	}
}
