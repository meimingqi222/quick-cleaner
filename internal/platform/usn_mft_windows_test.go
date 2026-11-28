package platform

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestUSNReplayResolvesInaccessibleDirectory(t *testing.T) {
	const directory = uint64(0x000b000000002000)
	const ancestor = uint64(0x0006000000001000)
	const root = uint64(0x0005000000000005)
	info := USNJournalInfo{JournalID: 7, NextUSN: 100}
	records := []USNRecord{
		{USN: 10, FileRef: 500, ParentFileRef: directory, Reason: USNReasonDataExtend, Name: "changed.bin"},
	}
	live := func(uint64) (string, error) { return "", windows.ERROR_ACCESS_DENIED }
	for _, tc := range []struct {
		name   string
		parent uint64
		ref    uint64
		attrs  uint32
		err    error
	}{
		{name: "verified chain", parent: ancestor, ref: directory, attrs: usnFileAttrDirectory},
		{name: "reused record", parent: ancestor, ref: directory + 1<<48, attrs: usnFileAttrDirectory, err: ErrUSNMalformed},
		{name: "cycle", parent: directory, ref: directory, attrs: usnFileAttrDirectory, err: errUSNParentCycle},
		{name: "reparse point", parent: ancestor, ref: directory, attrs: usnFileAttrDirectory | usnFileAttrReparsePoint, err: ErrUSNMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := newUSNFRNResolver(0, `C:\`)
			resolver.lookupPath = live
			resolver.lookupDirectory = func(frn uint64) (USNRecord, error) {
				if frn == directory {
					return USNRecord{FileRef: tc.ref, ParentFileRef: tc.parent, FileAttributes: tc.attrs, Name: "private"}, nil
				}
				return USNRecord{FileRef: ancestor, ParentFileRef: root, FileAttributes: usnFileAttrDirectory, Name: "data"}, nil
			}
			if tc.err != nil {
				if _, err := resolver.resolve(directory); !errors.Is(err, tc.err) {
					t.Fatalf("resolve error = %v, want %v", err, tc.err)
				}
			}
			got := ReduceUSNRecords(`C:\`, "", 7, 0, info, records, resolver.resolve)
			if tc.err != nil {
				if !got.RequiresFullScan {
					t.Fatalf("unverified path must trigger rebuild: %+v", got)
				}
				return
			}
			if got.RequiresFullScan || !reflect.DeepEqual(got.Paths, []string{`C:\data\private\changed.bin`}) {
				t.Fatalf("expected incremental replay through verified directory chain, got %+v", got)
			}
		})
	}
}

func TestUSNDirectoryEnumerationRequiresExactReference(t *testing.T) {
	const frn = uint64(0x000b000000001000)
	dir := buildUSNV2Record(10, frn, MFTRootRecord, 0, usnFileAttrDirectory, "dir")
	otherDir := buildUSNV2Record(20, frn+1, MFTRootRecord, 0, usnFileAttrDirectory, "other")
	data := wrapUSNBuffer(0, dir, otherDir)
	if rec, err := findUSNDirectoryRecord(data, frn); err != nil || rec.Name != "dir" {
		t.Fatalf("lookup = (%+v, %v), want dir", rec, err)
	}
	for _, missing := range []uint64{frn - 1, frn + 1<<48} {
		if _, err := findUSNDirectoryRecord(data, missing); !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			t.Fatalf("lookup of %#x returned %v, want file not found", missing, err)
		}
	}
	if _, err := findUSNDirectoryRecord(data[:8+len(dir)-1], frn); !errors.Is(err, ErrUSNMalformed) {
		t.Fatalf("truncated record returned %v, want malformed USN", err)
	}
}

func TestUSNDirectoryEnumerationOnNTFS(t *testing.T) {
	dir := t.TempDir()
	volume, mount, err := openUSNVolumeHandle(VolumeFromMountPoint(filepath.VolumeName(dir) + `\`))
	if errors.Is(err, ErrUSNUnavailable) {
		t.Skipf("raw NTFS volume unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(volume)
	if _, err := queryUSNJournalHandle(volume); errors.Is(err, ErrUSNUnavailable) || errors.Is(err, ErrUSNJournalInactive) {
		t.Skipf("NTFS USN journal unavailable: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
	handle, err := openUSNHintHandle(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		t.Fatal(err)
	}
	frn := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	resolver := newUSNFRNResolver(handle, mount)
	resolver.lookupPath = func(uint64) (string, error) { return "", windows.ERROR_ACCESS_DENIED }
	resolver.lookupDirectory = newUSNDirectoryLookup(context.Background(), volume)
	path, err := resolver.resolve(frn)
	if err != nil {
		t.Fatal(err)
	}
	got, gotOK := CanonicalAppPath(path)
	want, wantOK := CanonicalAppPath(dir)
	if !gotOK || !wantOK || !strings.EqualFold(got, want) {
		t.Fatalf("enumerated directory = %q (canonical %q), want %q", path, got, want)
	}
}

func TestUSNResolveFromMFTReusesMemoAndCachesAncestors(t *testing.T) {
	const root = uint64(0x0005000000000005)
	const dirA = uint64(0x0001000000000100)
	const dirB = uint64(0x0001000000000200)
	const dirC = uint64(0x0001000000000300)
	const dirD = uint64(0x0001000000000400)

	lookups := make(map[uint64]int)
	resolver := newUSNFRNResolver(0, `C:\`)
	resolver.lookupPath = func(frn uint64) (string, error) {
		if frn == dirA {
			return `C:\A`, nil
		}
		return "", windows.ERROR_ACCESS_DENIED
	}
	resolver.lookupDirectory = func(frn uint64) (USNRecord, error) {
		lookups[frn]++
		switch frn {
		case dirB:
			return USNRecord{FileRef: dirB, ParentFileRef: dirA, FileAttributes: usnFileAttrDirectory, Name: "B"}, nil
		case dirC:
			return USNRecord{FileRef: dirC, ParentFileRef: dirB, FileAttributes: usnFileAttrDirectory, Name: "C"}, nil
		case dirD:
			return USNRecord{FileRef: dirD, ParentFileRef: dirB, FileAttributes: usnFileAttrDirectory, Name: "D"}, nil
		default:
			return USNRecord{FileRef: dirA, ParentFileRef: root, FileAttributes: usnFileAttrDirectory, Name: "A"}, nil
		}
	}

	// Pre-populate dirA in memo via normal OpenFileById path.
	if p, err := resolver.resolve(dirA); err != nil || p != `C:\A` {
		t.Fatalf("resolve(dirA) = (%q, %v)", p, err)
	}
	// Resolving dirC stops at memoized dirA and caches dirB in memo too.
	if p, err := resolver.resolve(dirC); err != nil || p != `C:\A\B\C` {
		t.Fatalf("resolve(dirC) = (%q, %v)", p, err)
	}
	if lookups[dirA] != 0 {
		t.Fatalf("expected dirA to be reused from memo, got %d MFT lookups", lookups[dirA])
	}
	// Resolving sibling dirD hits memoized dirB immediately without looking up dirB again.
	if p, err := resolver.resolve(dirD); err != nil || p != `C:\A\B\D` {
		t.Fatalf("resolve(dirD) = (%q, %v)", p, err)
	}
	if lookups[dirB] != 1 {
		t.Fatalf("expected dirB MFT lookup count 1, got %d", lookups[dirB])
	}
}
