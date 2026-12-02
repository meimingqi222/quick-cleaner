package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

func buildUSNV2Record(usn int64, fileRef, parentRef uint64, reason, attrs uint32, name string) []byte {
	units := utf16.Encode([]rune(name))
	nameBytes := len(units) * 2
	recLen := (usnRecordV2MinSize + nameBytes + 7) &^ 7
	b := make([]byte, recLen)
	le := binary.LittleEndian
	le.PutUint32(b[0:4], uint32(recLen))
	le.PutUint16(b[4:6], 2)
	le.PutUint16(b[6:8], 0)
	le.PutUint64(b[8:16], fileRef)
	le.PutUint64(b[16:24], parentRef)
	le.PutUint64(b[24:32], uint64(usn))
	le.PutUint32(b[40:44], reason)
	le.PutUint32(b[52:56], attrs)
	le.PutUint16(b[56:58], uint16(nameBytes))
	le.PutUint16(b[58:60], usnRecordV2MinSize)
	for i, u := range units {
		le.PutUint16(b[usnRecordV2MinSize+i*2:], u)
	}
	return b
}

func buildUSNV3Record(usn int64, fileRefLow, fileRefHigh, parentRefLow, parentRefHigh uint64, reason, attrs uint32, name string) []byte {
	units := utf16.Encode([]rune(name))
	nameBytes := len(units) * 2
	recLen := (usnRecordV3MinSize + nameBytes + 7) &^ 7
	b := make([]byte, recLen)
	le := binary.LittleEndian
	le.PutUint32(b[0:4], uint32(recLen))
	le.PutUint16(b[4:6], 3)
	le.PutUint16(b[6:8], 0)
	le.PutUint64(b[8:16], fileRefLow)
	le.PutUint64(b[16:24], fileRefHigh)
	le.PutUint64(b[24:32], parentRefLow)
	le.PutUint64(b[32:40], parentRefHigh)
	le.PutUint64(b[40:48], uint64(usn))
	le.PutUint32(b[56:60], reason)
	le.PutUint32(b[68:72], attrs)
	le.PutUint16(b[72:74], uint16(nameBytes))
	le.PutUint16(b[74:76], usnRecordV3MinSize)
	for i, u := range units {
		le.PutUint16(b[usnRecordV3MinSize+i*2:], u)
	}
	return b
}

func wrapUSNBuffer(nextUSN int64, recs ...[]byte) []byte {
	var buf []byte
	var hdr [8]byte
	binary.LittleEndian.PutUint64(hdr[:], uint64(nextUSN))
	buf = append(buf, hdr[:]...)
	for _, r := range recs {
		buf = append(buf, r...)
	}
	return buf
}

func TestUSNParseRecordsV2AndV3(t *testing.T) {
	r1 := buildUSNV2Record(100, 0x000100000000002a, 0x0005000000000005, USNReasonFileCreate|USNReasonClose, 0x20, "hello.txt")
	r2 := buildUSNV3Record(160, 0x0002000000000099, 0, 0x000100000000002a, 0, USNReasonRenameNewName, usnFileAttrDirectory, "中文😀")
	buf := wrapUSNBuffer(240, r1, r2)

	nextUSN, recs, err := ParseUSNRecords(buf)
	if err != nil {
		t.Fatalf("ParseUSNRecords failed: %v", err)
	}
	if nextUSN != 240 {
		t.Fatalf("nextUSN = %d, want 240", nextUSN)
	}
	want := []USNRecord{
		{
			USN:            100,
			FileRef:        0x000100000000002a,
			ParentFileRef:  0x0005000000000005,
			Reason:         USNReasonFileCreate | USNReasonClose,
			FileAttributes: 0x20,
			Name:           "hello.txt",
		},
		{
			USN:            160,
			FileRef:        0x0002000000000099,
			ParentFileRef:  0x000100000000002a,
			Reason:         USNReasonRenameNewName,
			FileAttributes: usnFileAttrDirectory,
			Name:           "中文😀",
		},
	}
	if !reflect.DeepEqual(recs, want) {
		t.Fatalf("records = %+v, want %+v", recs, want)
	}

	// Empty record list with valid 8-byte nextUSN header succeeds.
	nextEmpty, emptyRecs, err := ParseUSNRecords(wrapUSNBuffer(512))
	if err != nil || nextEmpty != 512 || len(emptyRecs) != 0 {
		t.Fatalf("empty buffer = (%d, %v, %v)", nextEmpty, emptyRecs, err)
	}
}

func TestUSNParseRecordsRejectsMalformed(t *testing.T) {
	validV2 := buildUSNV2Record(10, 100, 5, USNReasonFileCreate, 0, "ok.txt")

	cases := []struct {
		name string
		buf  []byte
	}{
		{name: "too short header", buf: []byte{1, 2, 3}},
		{name: "trailing partial header", buf: append(wrapUSNBuffer(10), 1, 2, 3, 4)},
		{name: "zero record length", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint32(b[0:4], 0)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "record length exceeds buffer", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint32(b[0:4], uint32(len(b)+8))
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v2 shorter than min size", buf: func() []byte {
			b := make([]byte, 40)
			binary.LittleEndian.PutUint32(b[0:4], 40)
			binary.LittleEndian.PutUint16(b[4:6], 2)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v3 shorter than min size", buf: func() []byte {
			b := make([]byte, 64)
			binary.LittleEndian.PutUint32(b[0:4], 64)
			binary.LittleEndian.PutUint16(b[4:6], 3)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "unsupported major version", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint16(b[4:6], 4)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v2 filename offset before header", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint16(b[58:60], 56)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v2 filename odd length", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint16(b[56:58], 5)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v2 filename out of bounds", buf: func() []byte {
			b := append([]byte(nil), validV2...)
			binary.LittleEndian.PutUint16(b[56:58], 200)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v2 filename embedded NUL", buf: func() []byte {
			b := buildUSNV2Record(10, 100, 5, USNReasonFileCreate, 0, "ab")
			binary.LittleEndian.PutUint16(b[usnRecordV2MinSize+2:], 0)
			return wrapUSNBuffer(10, b)
		}()},
		{name: "v3 nonzero high file ref fails closed", buf: wrapUSNBuffer(10,
			buildUSNV3Record(10, 100, 1, 5, 0, USNReasonFileCreate, 0, "a.txt"))},
		{name: "v3 nonzero high parent ref fails closed", buf: wrapUSNBuffer(10,
			buildUSNV3Record(10, 100, 0, 5, 2, USNReasonFileCreate, 0, "a.txt"))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ParseUSNRecords(tc.buf); !errors.Is(err, ErrUSNMalformed) {
				t.Fatalf("ParseUSNRecords(%s) err = %v, want ErrUSNMalformed", tc.name, err)
			}
		})
	}
}

func TestUSNReduceJournalContinuityFailClosed(t *testing.T) {
	baseInfo := USNJournalInfo{
		JournalID:      777,
		FirstUSN:       100,
		LowestValidUSN: 120,
		NextUSN:        500,
		MaxUSN:         10000,
	}

	// JournalIdChanged: zero or mismatched journal ID.
	for _, tc := range []struct {
		name      string
		sinceID   uint64
		journalID uint64
	}{
		{"zero journal id", 0, 0},
		{"mismatched journal id", 776, 777},
	} {
		info := baseInfo
		info.JournalID = tc.journalID
		got := ReduceUSNRecords(`C:\`, "", tc.sinceID, 200, info, nil, nil)
		if !got.RequiresFullScan || got.FullScanReason != "JournalIdChanged" {
			t.Fatalf("%s: got %+v, want JournalIdChanged", tc.name, got)
		}
	}

	// JournalWrapped: below LowestValidUSN, below FirstUSN, or ahead of NextUSN.
	for _, tc := range []struct {
		name     string
		sinceUSN int64
		info     USNJournalInfo
	}{
		{"below LowestValidUSN", 119, baseInfo},
		{"below FirstUSN", 99, USNJournalInfo{JournalID: 777, FirstUSN: 100, LowestValidUSN: 50, NextUSN: 500}},
		{"ahead of NextUSN", 501, baseInfo},
	} {
		got := ReduceUSNRecords(`C:\`, "", 777, tc.sinceUSN, tc.info, nil, nil)
		if !got.RequiresFullScan || got.FullScanReason != "JournalWrapped" {
			t.Fatalf("%s: got %+v, want JournalWrapped", tc.name, got)
		}
	}
}

func TestUSNReduceCreateModifyDeleteRenameAndNoise(t *testing.T) {
	info := USNJournalInfo{JournalID: 42, FirstUSN: 10, LowestValidUSN: 10, NextUSN: 900}
	live := map[uint64]string{
		100: `C:\Users\Alice`,
		200: `C:\Users\Alice\Docs`,
	}
	resolve := func(frn uint64) (string, error) {
		return live[frn], nil
	}

	records := []USNRecord{
		// Noise: pure security, EA, indexable, bare close, dir basic-info only -> ignored.
		{USN: 20, FileRef: 301, ParentFileRef: 100, Reason: USNReasonSecurityChange | USNReasonClose, Name: "sec.txt"},
		{USN: 21, FileRef: 302, ParentFileRef: 100, Reason: USNReasonIndexableChange, Name: "idx.txt"},
		{USN: 22, FileRef: 303, ParentFileRef: 100, Reason: USNReasonEAChange | USNReasonClose, Name: "ea.txt"},
		{USN: 23, FileRef: 304, ParentFileRef: 100, Reason: USNReasonClose, Name: "close.txt"},
		{USN: 24, FileRef: 200, ParentFileRef: 100, Reason: USNReasonBasicInfoChange | USNReasonClose, FileAttributes: usnFileAttrDirectory, Name: "Docs"},

		// File events -> Paths.
		{USN: 30, FileRef: 310, ParentFileRef: 100, Reason: USNReasonFileCreate | USNReasonDataExtend | USNReasonClose, Name: "new.bin"},
		{USN: 31, FileRef: 311, ParentFileRef: 200, Reason: USNReasonDataOverwrite, Name: "edit.txt"},
		{USN: 32, FileRef: 312, ParentFileRef: 200, Reason: USNReasonBasicInfoChange | USNReasonClose, Name: "touched.txt"},
		{USN: 33, FileRef: 313, ParentFileRef: 200, Reason: USNReasonFileDelete | USNReasonClose, Name: "gone.txt"},
		{USN: 34, FileRef: 314, ParentFileRef: 100, Reason: USNReasonRenameOldName, Name: "old.txt"},
		{USN: 35, FileRef: 314, ParentFileRef: 200, Reason: USNReasonRenameNewName | USNReasonClose, Name: "moved.txt"},

		// Directory create / rename / reparse -> MustRescan (old dir name & dir delete -> Paths).
		{USN: 40, FileRef: 401, ParentFileRef: 100, Reason: USNReasonFileCreate, FileAttributes: usnFileAttrDirectory, Name: "NewDir"},
		{USN: 41, FileRef: 402, ParentFileRef: 100, Reason: USNReasonRenameOldName, FileAttributes: usnFileAttrDirectory, Name: "OldDir"},
		{USN: 42, FileRef: 402, ParentFileRef: 200, Reason: USNReasonRenameNewName, FileAttributes: usnFileAttrDirectory, Name: "MovedDir"},
		{USN: 43, FileRef: 403, ParentFileRef: 100, Reason: USNReasonReparsePointChange, FileAttributes: usnFileAttrDirectory | usnFileAttrReparsePoint, Name: "LinkDir"},
		{USN: 44, FileRef: 404, ParentFileRef: 100, Reason: USNReasonFileDelete, FileAttributes: usnFileAttrDirectory, Name: "DeletedDir"},
	}

	got := ReduceUSNRecords(`C:\`, "", 42, 10, info, records, resolve)
	if got.RequiresFullScan {
		t.Fatalf("unexpected full scan: %+v", got)
	}
	if got.JournalID != 42 || got.NextUSN != 900 || got.RawEventCount != len(records) {
		t.Fatalf("metadata mismatch: %+v", got)
	}
	wantPaths := []string{
		`C:\Users\Alice\DeletedDir`,
		`C:\Users\Alice\Docs\edit.txt`,
		`C:\Users\Alice\Docs\gone.txt`,
		`C:\Users\Alice\Docs\moved.txt`,
		`C:\Users\Alice\Docs\touched.txt`,
		`C:\Users\Alice\new.bin`,
		`C:\Users\Alice\old.txt`,
		`C:\Users\Alice\OldDir`,
	}
	wantRescan := []string{
		`C:\Users\Alice\Docs\MovedDir`,
		`C:\Users\Alice\LinkDir`,
		`C:\Users\Alice\NewDir`,
	}
	if !reflect.DeepEqual(got.Paths, wantPaths) {
		t.Fatalf("Paths =\n%v\nwant:\n%v", got.Paths, wantPaths)
	}
	if !reflect.DeepEqual(got.MustRescan, wantRescan) {
		t.Fatalf("MustRescan =\n%v\nwant:\n%v", got.MustRescan, wantRescan)
	}
}

func TestUSNReduceDeletedSubtreeResolvedViaLocalFRNChain(t *testing.T) {
	info := USNJournalInfo{JournalID: 99, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	// None of the deleted directories resolve via OpenFileById anymore; only root FRN 5 (with sequence number) anchors the chain.
	resolve := func(frn uint64) (string, error) {
		return "", errors.New("file no longer exists")
	}

	rootFRN := uint64(0x0005000000000005)
	records := []USNRecord{
		// Leaf deleted first, then inner dir, then outer dir (typical recursive delete order).
		{USN: 100, FileRef: 300, ParentFileRef: 200, Reason: USNReasonFileDelete | USNReasonClose, Name: "deep.log"},
		{USN: 110, FileRef: 200, ParentFileRef: 100, Reason: USNReasonFileDelete | USNReasonClose, FileAttributes: usnFileAttrDirectory, Name: "sub"},
		{USN: 120, FileRef: 100, ParentFileRef: rootFRN, Reason: USNReasonFileDelete | USNReasonClose, FileAttributes: usnFileAttrDirectory, Name: "TempTree"},
	}

	got := ReduceUSNRecords(`C:\`, "", 99, 0, info, records, resolve)
	if got.RequiresFullScan {
		t.Fatalf("deleted subtree should resolve via local FRN chain, got %+v", got)
	}
	wantPaths := []string{
		`C:\TempTree`,
		`C:\TempTree\sub`,
		`C:\TempTree\sub\deep.log`,
	}
	if !reflect.DeepEqual(got.Paths, wantPaths) {
		t.Fatalf("Paths = %v, want %v", got.Paths, wantPaths)
	}
}

func TestUSNReduceUnresolvedFRNAndCycleFailClosed(t *testing.T) {
	info := USNJournalInfo{JournalID: 7, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 100}
	failResolve := func(uint64) (string, error) { return "", nil }

	// Missing parent FRN -> UnresolvedFRN.
	got := ReduceUSNRecords(`C:\`, "", 7, 0, info, []USNRecord{
		{USN: 10, FileRef: 500, ParentFileRef: 9999, Reason: USNReasonFileCreate, Name: "orphan.txt"},
	}, failResolve)
	if !got.RequiresFullScan || !strings.HasSuffix(got.FullScanReason, "missing parent lineage") {
		t.Fatalf("missing parent should fail closed: %+v", got)
	}

	// Cycle in local FRN map -> must not hang, must fail closed.
	got = ReduceUSNRecords(`C:\`, "", 7, 0, info, []USNRecord{
		{USN: 10, FileRef: 10, ParentFileRef: 20, Reason: USNReasonFileDelete, FileAttributes: usnFileAttrDirectory, Name: "a"},
		{USN: 11, FileRef: 20, ParentFileRef: 10, Reason: USNReasonFileDelete, FileAttributes: usnFileAttrDirectory, Name: "b"},
	}, failResolve)
	if !got.RequiresFullScan || !strings.HasSuffix(got.FullScanReason, "parent lineage cycle") {
		t.Fatalf("FRN cycle should fail closed: %+v", got)
	}

	// Resolver returning a path outside mount -> fail closed.
	got = ReduceUSNRecords(`C:\`, "", 7, 0, info, []USNRecord{
		{USN: 10, FileRef: 500, ParentFileRef: 50, Reason: USNReasonFileCreate, Name: "x.txt"},
	}, func(frn uint64) (string, error) {
		return `D:\OtherVolume`, nil
	})
	if !got.RequiresFullScan || !strings.HasSuffix(got.FullScanReason, "path outside volume") {
		t.Fatalf("out-of-mount path should fail closed: %+v", got)
	}
}

func TestUSNReduceReportsFirstUnresolvedRecord(t *testing.T) {
	info := USNJournalInfo{JournalID: 7, NextUSN: 100}
	records := []USNRecord{
		{USN: 10, FileRef: 500, ParentFileRef: 9999, Reason: USNReasonFileCreate, Name: "private.txt"},
		{USN: 20, FileRef: 501, ParentFileRef: 9998, Reason: USNReasonFileDelete, Name: "later.txt"},
	}
	got := ReduceUSNRecords(`C:\`, "", 7, 0, info, records, func(uint64) (string, error) {
		return "", errors.New("OpenFileById: access denied")
	})
	const want = "UnresolvedFRN usn=10 frn=0x1f4 parent=0x270f flags=0x100: missing parent lineage at frn=0x270f: OpenFileById: access denied"
	if !got.RequiresFullScan || got.FullScanReason != want {
		t.Fatalf("expected diagnostic for first unresolved record, got %q", got.FullScanReason)
	}
}

func TestUSNReduceFiltersCacheDirAndNTFSMetadata(t *testing.T) {
	info := USNJournalInfo{JournalID: 11, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 200}
	live := map[uint64]string{
		11:  `C:\$Extend`,
		100: `C:\Users\Me\AppData\Local\QuickCleaner\Cache`,
		101: `C:\Users\Me\AppData\Local\QuickCleaner\Cache-Neighbor`,
		102: `C:\$Recycle.Bin`,
	}
	resolve := func(frn uint64) (string, error) {
		return live[frn], nil
	}

	records := []USNRecord{
		// Root NTFS metadata -> filtered.
		{USN: 1, FileRef: 0, ParentFileRef: MFTRootRecord, Reason: USNReasonDataExtend, Name: "$MFT"},
		{USN: 2, FileRef: 2, ParentFileRef: MFTRootRecord, Reason: USNReasonDataOverwrite, Name: "$LogFile"},
		{USN: 3, FileRef: 30, ParentFileRef: 11, Reason: USNReasonDataExtend, Name: "$UsnJrnl"},
		// Unresolvable parent for $UsnJrnl must still be ignored rather than failing closed.
		{USN: 4, FileRef: 31, ParentFileRef: 88888, Reason: USNReasonDataExtend, Name: "$UsnJrnl"},
		// Case-insensitive cacheDir filter with separator boundary.
		{USN: 5, FileRef: 200, ParentFileRef: 100, Reason: USNReasonFileCreate, Name: "index.v7"},
		{USN: 6, FileRef: 201, ParentFileRef: 101, Reason: USNReasonFileCreate, Name: "keep.txt"},
		// $Recycle.Bin is user-visible disk usage and must NOT be filtered as NTFS metadata.
		{USN: 7, FileRef: 202, ParentFileRef: 102, Reason: USNReasonFileCreate, Name: "$R12345.zip"},
	}

	got := ReduceUSNRecords(`C:\`, `c:\users\me\appdata\local\quickcleaner\cache`, 11, 0, info, records, resolve)
	if got.RequiresFullScan {
		t.Fatalf("unexpected full scan: %+v", got)
	}
	wantPaths := []string{
		`C:\$Recycle.Bin\$R12345.zip`,
		`C:\Users\Me\AppData\Local\QuickCleaner\Cache-Neighbor\keep.txt`,
	}
	if !reflect.DeepEqual(got.Paths, wantPaths) {
		t.Fatalf("Paths = %v, want %v", got.Paths, wantPaths)
	}
}

func TestUSNReadLoopDeliveredWatermarkAndBounds(t *testing.T) {
	info := USNJournalInfo{JournalID: 1, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	rec1 := buildUSNV2Record(120, 10, MFTRootRecord, USNReasonFileCreate, 0, "a.txt")

	// 1. Truncated reply (<8 bytes) must fail closed with ErrUSNMalformed.
	if _, err := readUSNLoop(context.Background(), info, 100, 100, func(int64) ([]byte, error) {
		return []byte{1, 2, 3, 4}, nil
	}); !errors.Is(err, ErrUSNMalformed) {
		t.Fatalf("short chunk err = %v, want ErrUSNMalformed", err)
	}

	// 2. Header-only 8-byte reply captures kernel nextUSN; when nextUSN reaches
	// targetUSN, loop completes with deliveredUSN == nextUSN and Incomplete == false.
	got, err := readUSNLoop(context.Background(), info, 100, 100, func(start int64) ([]byte, error) {
		if start != 100 {
			t.Fatalf("unexpected startUSN %d", start)
		}
		return wrapUSNBuffer(500), nil
	})
	if err != nil || got.deliveredUSN != 500 || got.incomplete || len(got.records) != 0 {
		t.Fatalf("header-only at target = (%+v, %v)", got, err)
	}

	// 3. Header-only 8-byte reply stopping before targetUSN advances only to
	// kernel nextUSN and marks Incomplete (never jumps to targetUSN).
	got, err = readUSNLoop(context.Background(), info, 100, 100, func(int64) ([]byte, error) {
		return wrapUSNBuffer(300), nil
	})
	if err != nil || got.deliveredUSN != 300 || !got.incomplete {
		t.Fatalf("header-only partial = (%+v, %v), want delivered=300 incomplete=true", got, err)
	}

	// 4. ERROR_HANDLE_EOF after one batch stops at delivered 200 (not 500) and
	// sets Incomplete == true.
	calls := 0
	got, err = readUSNLoop(context.Background(), info, 100, 100, func(start int64) ([]byte, error) {
		calls++
		if calls == 1 {
			return wrapUSNBuffer(200, rec1), nil
		}
		return nil, errUSNHandleEOF
	})
	if err != nil || got.deliveredUSN != 200 || !got.incomplete || len(got.records) != 1 {
		t.Fatalf("eof partial = (%+v, %v), want delivered=200 incomplete=true len=1", got, err)
	}

	// 5. Stalled nextUSN (<= curUSN) breaks without looping and keeps deliveredUSN.
	got, err = readUSNLoop(context.Background(), info, 100, 100, func(int64) ([]byte, error) {
		return wrapUSNBuffer(100, rec1), nil
	})
	if err != nil || got.deliveredUSN != 100 || !got.incomplete {
		t.Fatalf("stalled nextUSN = (%+v, %v), want delivered=100 incomplete=true", got, err)
	}

	// 6. Entry deleted mid-read returns JournalWrapped.
	got, err = readUSNLoop(context.Background(), info, 100, 100, func(int64) ([]byte, error) {
		return nil, errUSNJournalEntryDeleted
	})
	if err != nil || got.fullScanReason != "JournalWrapped" {
		t.Fatalf("deleted entry = (%+v, %v), want JournalWrapped", got, err)
	}

	// 7. Exceeding distinct record cap returns TooManyUSNRecords.
	rec2 := buildUSNV2Record(121, 11, MFTRootRecord, USNReasonFileCreate, 0, "b.txt")
	got, err = readUSNLoop(context.Background(), info, 100, 1, func(int64) ([]byte, error) {
		return wrapUSNBuffer(300, rec1, rec2), nil
	})
	if err != nil || got.fullScanReason != "TooManyUSNRecords" || got.rawCount != 2 {
		t.Fatalf("record cap = (%+v, %v), want TooManyUSNRecords", got, err)
	}
}

func TestUSNReadLoopCoalescesRepeatedFileWrites(t *testing.T) {
	info := USNJournalInfo{JournalID: 77, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	rootFRN := uint64(0x0005000000000005)
	var repeated [][]byte
	for i := 0; i < 40; i++ {
		reason := USNReasonDataOverwrite
		if i == 0 {
			reason = USNReasonFileCreate
		} else if i == 39 {
			reason = USNReasonDataExtend | USNReasonClose
		}
		repeated = append(repeated, buildUSNV2Record(int64(110+i), 500, rootFRN, reason, 0x20, "build.obj"))
	}
	// Root NTFS metadata should also be skipped without consuming maxRecords.
	repeated = append(repeated, buildUSNV2Record(200, 2, rootFRN, USNReasonDataExtend, 0x20, "$LogFile"))

	got, err := readUSNLoop(context.Background(), info, 100, 2, func(int64) ([]byte, error) {
		return wrapUSNBuffer(500, repeated...), nil
	})
	if err != nil || got.fullScanReason != "" || got.incomplete {
		t.Fatalf("coalesced repeated writes unexpectedly failed: %+v err=%v", got, err)
	}
	if len(got.records) != 1 {
		t.Fatalf("retained records = %d, want 1 coalesced record: %+v", len(got.records), got.records)
	}
	wantReasons := USNReasonFileCreate | USNReasonDataOverwrite | USNReasonDataExtend | USNReasonClose
	if got.records[0].Reason != wantReasons {
		t.Fatalf("coalesced Reason = %#x, want %#x", got.records[0].Reason, wantReasons)
	}
}

func TestUSNReduceHandlesEphemeralDeletedAndExtendMetadata(t *testing.T) {
	info := USNJournalInfo{JournalID: 78, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	live := map[uint64]string{
		200: `C:\LiveParent`,
	}
	resolve := func(frn uint64) (string, error) {
		return live[frn], nil
	}

	// Replay can ignore transient files and known metadata, and use the new
	// directory event to resolve children when the live lookup fails.
	records := []USNRecord{
		{USN: 10, FileRef: 900, ParentFileRef: 8888, Reason: USNReasonFileCreate | USNReasonFileDelete | USNReasonClose, Name: "temp.obj"},
		{USN: 11, FileRef: 901, ParentFileRef: 8889, Reason: USNReasonDataExtend, Name: "$TxfLogContainer00000000000000000001"},
		{USN: 12, FileRef: 902, ParentFileRef: 8890, Reason: USNReasonFileDelete, Name: "$Deleted"},
		{USN: 21, FileRef: 300, ParentFileRef: 200, Reason: USNReasonRenameNewName, FileAttributes: usnFileAttrDirectory, Name: "Moved"},
		{USN: 22, FileRef: 301, ParentFileRef: 300, Reason: USNReasonFileCreate, Name: "ok.txt"},
	}
	// Resolve only live parent 200 (not 300, forcing local lineage fallback).
	got := ReduceUSNRecords(`C:\`, "", 78, 0, info, records, resolve)
	if got.RequiresFullScan {
		t.Fatalf("unexpected full scan: %+v", got)
	}
	if !reflect.DeepEqual(got.Paths, []string{`C:\LiveParent\Moved\ok.txt`}) {
		t.Fatalf("Paths = %v, want [C:\\LiveParent\\Moved\\ok.txt]", got.Paths)
	}

	// 2. Non-ephemeral file (no FileCreate in batch) with missing parent MUST
	// still fail closed with UnresolvedFRN so existing tree entries never drift.
	failGot := ReduceUSNRecords(`C:\`, "", 78, 0, info, []USNRecord{
		{USN: 30, FileRef: 950, ParentFileRef: 9999, Reason: USNReasonFileDelete | USNReasonClose, Name: "preexisting.dat"},
	}, resolve)
	if !failGot.RequiresFullScan || !strings.HasPrefix(failGot.FullScanReason, "UnresolvedFRN") {
		t.Fatalf("preexisting delete with missing parent must fail closed: %+v", failGot)
	}

	// The old path may still be present in the index even if the new path resolves.
	got = ReduceUSNRecords(`C:\`, "", 78, 0, info, []USNRecord{
		{USN: 20, FileRef: 300, ParentFileRef: 7777, Reason: USNReasonRenameOldName, FileAttributes: usnFileAttrDirectory, Name: "Moved"},
		{USN: 21, FileRef: 300, ParentFileRef: 200, Reason: USNReasonRenameNewName, FileAttributes: usnFileAttrDirectory, Name: "Moved"},
	}, resolve)
	if !got.RequiresFullScan || !strings.Contains(got.FullScanReason, "usn=20") {
		t.Fatalf("unresolved old rename path must fail closed: %+v", got)
	}
}

func TestUSNReadLoopFiltersNoiseFilesPreservesDirLineageAndWatermark(t *testing.T) {
	info := USNJournalInfo{JournalID: 55, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	rootFRN := uint64(0x0005000000000005)

	// Chunk 1 (100 -> 200): 10 pure noise file records (exceeds maxRecords=4 if not filtered).
	var noiseOnly [][]byte
	for i := 0; i < 10; i++ {
		reason := USNReasonSecurityChange | USNReasonClose
		if i%2 == 1 {
			reason = USNReasonIndexableChange | USNReasonEAChange
		}
		noiseOnly = append(noiseOnly, buildUSNV2Record(int64(110+i), uint64(1000+i), rootFRN, reason, 0x20, "noise.tmp"))
	}

	// Chunk 2 (200 -> 350): deleted child file + noise-only parent directory record (must keep dir for FRN lineage) + more noise files.
	dirNoise := buildUSNV2Record(210, 700, rootFRN, USNReasonSecurityChange|USNReasonClose, usnFileAttrDirectory, "OldDir")
	childDel := buildUSNV2Record(220, 701, 700, USNReasonFileDelete|USNReasonClose, 0x20, "leaf.log")
	extraNoise := buildUSNV2Record(230, 1050, rootFRN, USNReasonClose, 0x20, "ignored.log")

	// Chunk 3 (350 -> 500): one real file create + more noise files.
	fileCreate := buildUSNV2Record(400, 702, rootFRN, USNReasonFileCreate|USNReasonClose, 0x20, "fresh.dat")
	tailNoise := buildUSNV2Record(410, 1060, rootFRN, USNReasonObjectIDChange, 0x20, "oid.dat")

	chunks := map[int64][]byte{
		100: wrapUSNBuffer(200, noiseOnly...),
		200: wrapUSNBuffer(350, dirNoise, childDel, extraNoise),
		350: wrapUSNBuffer(500, fileCreate, tailNoise),
	}
	got, err := readUSNLoop(context.Background(), info, 100, 4, func(start int64) ([]byte, error) {
		b, ok := chunks[start]
		if !ok {
			t.Fatalf("unexpected startUSN %d", start)
		}
		return b, nil
	})
	if err != nil {
		t.Fatalf("readUSNLoop failed: %v", err)
	}
	if got.fullScanReason != "" || got.incomplete || got.deliveredUSN != 500 {
		t.Fatalf("noise chunks must advance cleanly to targetUSN: %+v", got)
	}
	if got.rawCount != 15 {
		t.Fatalf("rawCount = %d, want 15", got.rawCount)
	}
	// Retained records: dirNoise + childDel + fileCreate (3 <= maxRecords=4).
	if len(got.records) != 3 {
		t.Fatalf("retained records = %d, want 3 (%+v)", len(got.records), got.records)
	}

	// Verify directory lineage survived filtering so ReduceUSNRecords resolves deleted leaf without OpenFileById.
	reduced := ReduceUSNRecords(`C:\`, "", 55, 100, info, got.records, nil)
	if reduced.RequiresFullScan {
		t.Fatalf("unexpected full scan after noise filtering: %+v", reduced)
	}
	wantPaths := []string{
		`C:\fresh.dat`,
		`C:\OldDir\leaf.log`,
	}
	if !reflect.DeepEqual(reduced.Paths, wantPaths) {
		t.Fatalf("Paths = %v, want %v", reduced.Paths, wantPaths)
	}

	// Noise-only chunk followed by EOF must still preserve strict deliveredUSN watermark and Incomplete=true.
	eofCalls := 0
	partial, err := readUSNLoop(context.Background(), info, 100, 4, func(start int64) ([]byte, error) {
		eofCalls++
		if eofCalls == 1 {
			return wrapUSNBuffer(200, noiseOnly...), nil
		}
		return nil, errUSNHandleEOF
	})
	if err != nil || partial.deliveredUSN != 200 || !partial.incomplete || len(partial.records) != 0 || partial.rawCount != 10 {
		t.Fatalf("noise+EOF watermark mismatch: %+v err=%v", partial, err)
	}

	// Malformed noise file record (embedded NUL in filename) must still fail closed with ErrUSNMalformed.
	badNoise := buildUSNV2Record(150, 999, rootFRN, USNReasonSecurityChange, 0x20, "ab")
	binary.LittleEndian.PutUint16(badNoise[usnRecordV2MinSize+2:], 0)
	if _, err := readUSNLoop(context.Background(), info, 100, 10, func(int64) ([]byte, error) {
		return wrapUSNBuffer(500, badNoise), nil
	}); !errors.Is(err, ErrUSNMalformed) {
		t.Fatalf("malformed noise record err = %v, want ErrUSNMalformed", err)
	}
}

func TestUSNReduceCaseOnlyRenameSecurityAndHardLink(t *testing.T) {
	info := USNJournalInfo{JournalID: 88, FirstUSN: 0, LowestValidUSN: 0, NextUSN: 500}
	live := map[uint64]string{
		100: `C:\Work`,
	}
	resolve := func(frn uint64) (string, error) {
		return live[frn], nil
	}

	// P2-1: Case-only rename Foo.txt -> foo.txt must keep the new casing ("foo.txt")
	// even though ASCII 'F' sorts before 'f'.
	// P2-2: Directory USNReasonSecurityChange must populate SecurityChanged.
	records := []USNRecord{
		{USN: 10, FileRef: 500, ParentFileRef: 100, Reason: USNReasonRenameOldName, Name: "Foo.txt"},
		{USN: 20, FileRef: 500, ParentFileRef: 100, Reason: USNReasonRenameNewName | USNReasonClose, Name: "foo.txt"},
		{USN: 30, FileRef: 501, ParentFileRef: 100, Reason: USNReasonSecurityChange, FileAttributes: usnFileAttrDirectory, Name: "LockedDir"},
		{USN: 31, FileRef: 502, ParentFileRef: 100, Reason: USNReasonSecurityChange, Name: "plain.txt"},
	}
	got := ReduceUSNRecords(`C:\`, "", 88, 0, info, records, resolve)
	if got.RequiresFullScan || got.HardLinkChanged {
		t.Fatalf("unexpected flags: %+v", got)
	}
	wantPaths := []string{`C:\Work\foo.txt`}
	if !reflect.DeepEqual(got.Paths, wantPaths) {
		t.Fatalf("case-only rename Paths = %v, want %v", got.Paths, wantPaths)
	}
	wantSec := []string{`C:\Work\LockedDir`}
	if !reflect.DeepEqual(got.SecurityChanged, wantSec) {
		t.Fatalf("SecurityChanged = %v, want %v", got.SecurityChanged, wantSec)
	}

	// P1-5: Non-metadata USNReasonHardLinkChange sets HardLinkChanged.
	hlRecords := []USNRecord{
		{USN: 40, FileRef: 600, ParentFileRef: 100, Reason: USNReasonHardLinkChange | USNReasonClose, Name: "shared.bin"},
	}
	gotHL := ReduceUSNRecords(`C:\`, "", 88, 0, info, hlRecords, resolve)
	if !gotHL.HardLinkChanged {
		t.Fatalf("expected HardLinkChanged=true, got %+v", gotHL)
	}
}

func TestUSNCoalescedRenameUsesLatestSpelling(t *testing.T) {
	info := USNJournalInfo{JournalID: 1, NextUSN: 100}
	batch := wrapUSNBuffer(100,
		buildUSNV2Record(1, 200, MFTRootRecord, USNReasonRenameOldName, 0, "File"),
		buildUSNV2Record(2, 200, MFTRootRecord, USNReasonRenameNewName, 0, "file"),
		buildUSNV2Record(3, 200, MFTRootRecord, USNReasonRenameOldName, 0, "file"),
		buildUSNV2Record(4, 200, MFTRootRecord, USNReasonRenameNewName, 0, "File"))
	read, err := readUSNLoop(t.Context(), info, 0, 8, func(int64) ([]byte, error) { return batch, nil })
	if err != nil {
		t.Fatal(err)
	}
	got := ReduceUSNRecords("C:\\", "", 1, 0, info, read.records, nil)
	if len(got.Paths) != 1 || got.Paths[0] != "C:\\File" {
		t.Fatalf("latest rename lost: %v", got.Paths)
	}
}
