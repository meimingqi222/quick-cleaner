package platform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"reflect"
	"testing"
	"unicode/utf16"
	"unsafe"
)

func mftTestResident(typ uint32, value []byte) []byte {
	a := make([]byte, (24+len(value)+7)&^7)
	mftLE.PutUint32(a, typ)
	mftLE.PutUint32(a[4:], uint32(len(a)))
	mftLE.PutUint32(a[16:], uint32(len(value)))
	mftLE.PutUint16(a[20:], 24)
	copy(a[24:], value)
	return a
}
func mftTestData(vcn, size uint64, runs []byte) []byte {
	a := make([]byte, (64+len(runs)+7)&^7)
	mftLE.PutUint32(a, 0x80)
	mftLE.PutUint32(a[4:], uint32(len(a)))
	a[8] = 1
	mftLE.PutUint64(a[16:], vcn)
	mftLE.PutUint16(a[32:], 64)
	mftLE.PutUint64(a[48:], size)
	copy(a[64:], runs)
	return a
}
func mftTestName(parent uint64, name string, ns byte) []byte {
	u := utf16.Encode([]rune(name))
	v := make([]byte, 66+len(u)*2)
	mftLE.PutUint64(v, parent)
	v[64] = byte(len(u))
	v[65] = ns
	for i, n := range u {
		mftLE.PutUint16(v[66+i*2:], n)
	}
	return mftTestResident(0x30, v)
}
func mftTestRecord(base uint64, dir bool, attrs ...[]byte) []byte {
	b := make([]byte, 1024)
	copy(b, "FILE")
	mftLE.PutUint16(b[4:], 48)
	mftLE.PutUint16(b[6:], 3)
	mftLE.PutUint16(b[20:], 56)
	mftLE.PutUint16(b[22:], 1)
	if dir {
		mftLE.PutUint16(b[22:], 3)
	}
	mftLE.PutUint64(b[32:], base)
	p := 56
	for _, a := range attrs {
		copy(b[p:], a)
		p += len(a)
	}
	mftLE.PutUint32(b[p:], 0xffffffff)
	return b
}
func mftTestProtect(b []byte) []byte {
	b = bytes.Clone(b)
	mftLE.PutUint16(b[48:], 0xbbaa)
	copy(b[50:52], b[510:512])
	copy(b[52:54], b[1022:1024])
	mftLE.PutUint16(b[510:], 0xbbaa)
	mftLE.PutUint16(b[1022:], 0xbbaa)
	return b
}
func mftTestList(typ uint32, no uint64, named bool) []byte {
	b := make([]byte, 32)
	mftLE.PutUint32(b, typ)
	mftLE.PutUint16(b[4:], 32)
	mftLE.PutUint64(b[16:], no)
	if named {
		b[6] = 1
	}
	return b
}

func TestMFTRunsSignedSparseAndMalformed(t *testing.T) {
	b := []byte{0x11, 16, 100, 0x01, 8, 0x81, 4}
	b = append(b, 0xfe, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0)
	got, err := mftParseRuns(b, 20)
	want := []mftRun{{20, 100, 16, false}, {36, 0, 8, true}, {44, 98, 4, false}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("runs=%+v err=%v", got, err)
	}
	for _, bad := range [][]byte{{0xf1, 1}, {0x1f, 1}, {0x10}, {0x11, 0, 3, 0}, {0x11, 1, 0xff, 0}, {0x11, 1, 2}} {
		if _, e := mftParseRuns(bad, 0); e == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
	got, err = mftParseRuns([]byte{0x11, 1, 2, 0, 0xff}, 0)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}
func TestMFTFixupRequiresEverySectorAndRestores(t *testing.T) {
	b := mftTestRecord(0, false)
	mftLE.PutUint16(b[510:], 0x1122)
	mftLE.PutUint16(b[1022:], 0x3344)
	protected := mftTestProtect(b)
	if err := mftFixup(protected, 512); err != nil || mftLE.Uint16(protected[510:]) != 0x1122 || mftLE.Uint16(protected[1022:]) != 0x3344 {
		t.Fatal("fixup", err)
	}
	for _, mutate := range []func([]byte){func(b []byte) { b[1022] ^= 1 }, func(b []byte) { mftLE.PutUint16(b[6:], 2) }, func(b []byte) { mftLE.PutUint16(b[4:], 1023) }} {
		bad := mftTestProtect(b)
		mutate(bad)
		if mftFixup(bad, 512) == nil {
			t.Fatal("accepted torn/incomplete USA")
		}
	}
}
func TestMFTRecordNamesStreamsExtensionsAndBounds(t *testing.T) {
	si := make([]byte, 32)
	mftLE.PutUint64(si[8:], 116444736000000000+123*10000000)
	named := mftTestResident(0x80, []byte("ignored"))
	named[9] = 1
	mftLE.PutUint16(named[10:], 24)
	rec := mftTestRecord(0, false, mftTestName(6, "SHORT~1", 2), mftTestName(7, "文件😀", 1), mftTestResident(0x10, si), mftTestData(0, 900, []byte{0}), mftTestData(8, 999999, []byte{0}), named)
	e, err := mftDecodeRecord(rec)
	if err != nil || !e.Used || e.Name != "文件😀" || e.Parent != 7 || e.Size != 900 || e.Mtime != 123 || !reflect.DeepEqual(e.LinkParents, []uint64{6, 7}) {
		t.Fatalf("entry=%+v err=%v", e, err)
	}
	ext := mftTestRecord(42, false, mftTestName(8, "link", 1), mftTestResident(0x80, []byte("abc")))
	e, err = mftDecodeRecord(ext)
	if err != nil || e.Used || e.BaseRecord != 42 || e.Size != 3 || !reflect.DeepEqual(e.LinkParents, []uint64{8}) {
		t.Fatal(e, err)
	}
	dir := mftTestRecord(0, true, mftTestName(5, "folder", 1), mftTestResident(0x80, []byte("abc")))
	e, err = mftDecodeRecord(dir)
	if err != nil || !e.IsDir || e.Size != 0 {
		t.Fatal(e, err)
	}
	for _, mutate := range []func([]byte){
		func(b []byte) { mftLE.PutUint16(b[20:], 65535) },
		func(b []byte) { mftLE.PutUint32(b[60:], 16) },
		func(b []byte) { mftLE.PutUint32(b[60:], 0) },
		func(b []byte) { mftLE.PutUint32(b[60:], 0xffffffff) },
		func(b []byte) { mftLE.PutUint16(b[76:], 900) },
		func(b []byte) { b[56+24+64] = 255 },
	} {
		b := bytes.Clone(rec)
		mutate(b)
		if _, err = mftDecodeRecord(b); err == nil {
			t.Fatal("accepted malformed attribute")
		}
	}
	bad := mftTestRecord(0, false, mftTestData(0, 1, []byte{0}))
	mftLE.PutUint32(bad[60:], 16)
	if _, err = mftDecodeRecord(bad); err == nil {
		t.Fatal("short nonresident header")
	}
}
func TestMFTPhysicalRunLocationsAndSparseHole(t *testing.T) {
	disk := make([]byte, 64)
	copy(disk[40:], "ABCD")
	copy(disk[8:], "WXYZ")
	runs := []mftRun{{2, 2, 1, false}, {0, 10, 1, false}, {1, 0, 1, true}}
	if err := mftOrderRuns(runs); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 12)
	if err := mftReadStream(context.Background(), bytes.NewReader(disk), runs, 4, 0, b); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, []byte{'A', 'B', 'C', 'D', 0, 0, 0, 0, 'W', 'X', 'Y', 'Z'}) {
		t.Fatalf("wrong VCN/LCN interpretation: %q", b)
	}
	if mftOrderRuns([]mftRun{{0, 10, 2, false}, {1, 20, 1, false}}) == nil {
		t.Fatal("overlap accepted")
	}
	if mftReadStream(context.Background(), bytes.NewReader(disk), []mftRun{{1, 2, 1, false}}, 4, 0, b) == nil {
		t.Fatal("gap concatenated away")
	}
}
func TestMFTAttributeListResidentAndNonresident(t *testing.T) {
	list := append(mftTestList(0x80, 42, false), mftTestList(0x80, 77, false)...)
	list = append(list, mftTestList(0x80, 42, false)...)
	list = append(list, mftTestList(0x80, 99, true)...)
	list = append(list, mftTestList(0x10, 88, false)...)
	for _, nonresident := range []bool{false, true} {
		a := mftTestResident(0x20, list)
		disk := make([]byte, 1024)
		copy(disk[512:], list)
		if nonresident {
			a = mftTestData(0, uint64(len(list)), []byte{0x11, 1, 1, 0})
			mftLE.PutUint32(a, 0x20)
		}
		got, err := mftReadList(context.Background(), mftTestAlignedReader{bytes.NewReader(disk)}, mftTestRecord(0, false, a), mftGeometry{Cluster: 512})
		if err != nil || !reflect.DeepEqual(got, []uint64{42, 77}) {
			t.Fatal(got, err)
		}
	}
	a := mftTestData(0, mftMaxAttrList+1, []byte{0})
	mftLE.PutUint32(a, 0x20)
	if _, err := mftReadList(context.Background(), bytes.NewReader(nil), mftTestRecord(0, false, a), mftGeometry{Cluster: 512}); err == nil {
		t.Fatal("unbounded list")
	}
}

type mftTestAlignedReader struct{ io.ReaderAt }

func (r mftTestAlignedReader) ReadAt(b []byte, offset int64) (int, error) {
	if offset%512 != 0 || len(b)%512 != 0 {
		return 0, errors.New("unaligned raw volume read")
	}
	return r.ReaderAt.ReadAt(b, offset)
}

func TestMFTBootAndGeometry(t *testing.T) {
	g := mftGeometry{Sector: 512, Cluster: 4096, Record: 1024, Start: 12, Valid: 8192}
	boot := make([]byte, 512)
	copy(boot[3:], "NTFS    ")
	mftLE.PutUint16(boot[11:], 512)
	boot[13] = 8
	boot[64] = 246 // -10: 2^10 bytes, not ten clusters.
	mftLE.PutUint64(boot[48:], 12)
	if err := g.validate(); err != nil {
		t.Fatal(err)
	}
	if err := mftValidateBoot(boot, g); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func([]byte){
		func(b []byte) { b[3] = 'X' },
		func(b []byte) { b[13] = 4 },
		func(b []byte) { b[64] = 128 },
		func(b []byte) { b[48] = 13 },
	} {
		b := bytes.Clone(boot)
		mutate(b)
		if mftValidateBoot(b, g) == nil {
			t.Fatal("mismatched boot geometry accepted")
		}
	}
	boot[64] = 1
	g.Record = g.Cluster
	if err := mftValidateBoot(boot, g); err != nil {
		t.Fatal("positive cluster record size", err)
	}
	for _, bad := range []mftGeometry{{}, {512, 0, 1024, 0, 8192}, {512, 4096, 0, 0, 8192}, {512, 4096, 1024, ^uint64(0), 8192}, {512, 4096, 1024, 1, ^uint64(0)}} {
		if bad.validate() == nil {
			t.Fatal("unsafe geometry accepted", bad)
		}
	}
}

type mftTestCancelReader struct {
	io.ReaderAt
	cancel context.CancelFunc
}

func (r mftTestCancelReader) ReadAt(b []byte, offset int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(b, offset)
	r.cancel()
	return n, err
}

func TestMFTCancelAfterRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := mftTestCancelReader{bytes.NewReader(make([]byte, 512)), cancel}
	if err := mftReadAt(ctx, r, make([]byte, 512), 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestMFTScanFixtureExtensionFragmentsAndRecordIndexes(t *testing.T) {
	g := mftGeometry{Sector: 512, Cluster: 512, Record: 1024, Start: 10, Valid: 8 * 1024}
	disk := make([]byte, 40*512)
	first := mftTestRecord(0, false, mftTestData(0, g.Valid, []byte{0x11, 8, 10, 0}), mftTestResident(0x20, mftTestList(0x80, 1, false)))
	ext := mftTestRecord(0x1000000000000, false, mftTestData(8, 0, []byte{0x11, 8, 30, 0}))
	copy(disk[10*512:], mftTestProtect(first))
	copy(disk[12*512:], mftTestProtect(ext))
	copy(disk[32*512:], mftTestProtect(mftTestRecord(0, true, mftTestName(5, ".", 1))))
	copy(disk[34*512:], mftTestProtect(mftTestRecord(0, false, mftTestName(5, "tail.bin", 1), mftTestResident(0x80, []byte("hello")))))
	res, err := mftScanReader(context.Background(), bytes.NewReader(disk), VolumeFromDriveLetter('D'), g)
	if err != nil || len(res.Entries) != 8 || res.RootRecord != 5 || !res.Entries[5].IsDir || res.Entries[6].Name != "tail.bin" || res.Entries[6].Size != 5 || res.Entries[4].Used || res.Volume != VolumeFromDriveLetter('D') {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = mftScanReader(ctx, bytes.NewReader(disk), VolumeID{}, g); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = mftScanReader(context.Background(), bytes.NewReader(disk[:6000]), VolumeID{}, g); err == nil {
		t.Fatal("short physical read accepted")
	}
}

// The volume's valid length can exceed both any fixed record count and the
// allocated runs. Rust reads what the runs hold; a large NTFS volume must not
// fail as corrupt.
func TestMFTRecordCountFollowsRunsNotAFixedCap(t *testing.T) {
	g := mftGeometry{Sector: 512, Cluster: 512, Record: 1024, Start: 10, Valid: 8 * 1024}
	disk := make([]byte, 40*512)
	first := mftTestRecord(0, false, mftTestData(0, g.Valid, []byte{0x11, 16, 10, 0}))
	copy(disk[10*512:], mftTestProtect(first))
	copy(disk[20*512:], mftTestProtect(mftTestRecord(0, true, mftTestName(5, ".", 1))))
	g.Valid = 32 * 1024 * 1024 * 1024
	res, err := mftScanReader(context.Background(), bytes.NewReader(disk), VolumeFromDriveLetter('D'), g)
	if err != nil {
		t.Fatalf("valid length beyond a fixed cap rejected: %v", err)
	}
	if len(res.Entries) != 8 || res.RecordsExpected != 8 || !res.Entries[5].IsDir {
		t.Fatalf("records must follow the allocated runs: %d expected=%d", len(res.Entries), res.RecordsExpected)
	}
}

func TestMFTArbitraryBytesNeverPanic(t *testing.T) {
	r := rand.New(rand.NewSource(123))
	for i := 0; i < 2000; i++ {
		b := make([]byte, r.Intn(2048))
		_, _ = r.Read(b)
		if i%2 == 0 && len(b) >= 48 {
			copy(b, "FILE")
			mftLE.PutUint16(b[20:], 48)
		}
		_, _ = mftDecodeRecord(b)
		_, _ = mftDataRuns(b)
		_, _ = mftListRecords(b)
		_, _ = mftParseRuns(b, 0)
		_ = mftFixup(b, 512)
	}
}

func TestMFTEntryTightAlignment(t *testing.T) {
	if got := unsafe.Sizeof(MFTEntry{}); got > 80 {
		t.Fatalf("sizeof(MFTEntry) = %d, want <= 80 (avoid alignment padding)", got)
	}
}

func TestMFTSinglePassDecodeUnusedAndLinkParents(t *testing.T) {
	// Unused record (flags&1 == 0) skips attribute walk even if attribute bytes are garbage,
	// while still validating header/magic/first-attr offset bounds.
	unused := mftTestRecord(0, false)
	mftLE.PutUint16(unused[22:], 0)
	// Write invalid attribute size=0 at pos=56; single-pass unused fast path must skip walking it.
	mftLE.PutUint32(unused[56:], 0x30)
	mftLE.PutUint32(unused[60:], 0)
	e, err := mftDecodeRecord(unused)
	if err != nil || e.Used || e.Name != "" || e.LinkParents != nil {
		t.Fatalf("unused record = (%+v, %v), want zero entry and nil error", e, err)
	}
	badHeader := bytes.Clone(unused)
	badHeader[0] = 'X'
	if _, err := mftDecodeRecord(badHeader); !errors.Is(err, ErrMFTCorrupt) {
		t.Fatalf("unused bad magic err = %v, want ErrMFTCorrupt", err)
	}
	badOffset := bytes.Clone(unused)
	mftLE.PutUint16(badOffset[20:], 1024)
	if _, err := mftDecodeRecord(badOffset); !errors.Is(err, ErrMFTCorrupt) {
		t.Fatalf("unused bad offset err = %v, want ErrMFTCorrupt", err)
	}

	// Single-parent file with both DOS 8.3 and Win32 names under the same parent
	// selects Win32 name and does NOT allocate LinkParents.
	single := mftTestRecord(0, false,
		mftTestName(5, "LONGFI~1.TXT", 2),
		mftTestName(5, "LongFileName.txt", 1),
		mftTestResident(0x80, []byte("payload")),
	)
	e, err = mftDecodeRecord(single)
	if err != nil || !e.Used || e.Name != "LongFileName.txt" || e.Parent != 5 || e.Size != 7 || e.LinkParents != nil {
		t.Fatalf("single-parent record = (%+v, %v), want LinkParents == nil", e, err)
	}

	// Multi-parent hardlink allocates LinkParents with all distinct parents.
	multi := mftTestRecord(0, false,
		mftTestName(5, "alias1.txt", 1),
		mftTestName(9, "alias2.txt", 1),
		mftTestResident(0x80, []byte("xy")),
	)
	e, err = mftDecodeRecord(multi)
	if err != nil || !e.Used || !reflect.DeepEqual(e.LinkParents, []uint64{5, 9}) {
		t.Fatalf("multi-parent record = (%+v, %v), want LinkParents [5 9]", e, err)
	}

	// Extension record retains LinkParents even with a single parent.
	ext := mftTestRecord(100, false, mftTestName(12, "ext-link.txt", 1))
	e, err = mftDecodeRecord(ext)
	if err != nil || e.Used || e.BaseRecord != 100 || !reflect.DeepEqual(e.LinkParents, []uint64{12}) {
		t.Fatalf("extension record = (%+v, %v), want LinkParents [12]", e, err)
	}

	// Valid FILE_NAME followed by corrupt trailing attribute must fail closed
	// without leaking partial fields or dirtying scratch.parents.
	var scratch mftDecodeScratch
	corruptTail := mftTestRecord(0, false, mftTestName(5, "good.txt", 1), mftTestName(6, "good2.txt", 1))
	// Overwrite end marker (0xffffffff) with a bogus attribute claiming size=0.
	endOff := 56 + len(mftTestName(5, "good.txt", 1)) + len(mftTestName(6, "good2.txt", 1))
	mftLE.PutUint32(corruptTail[endOff:], 0x80)
	mftLE.PutUint32(corruptTail[endOff+4:], 0)
	e, err = mftDecodeRecordScratch(corruptTail, &scratch)
	if !errors.Is(err, ErrMFTCorrupt) || e.Used || e.Name != "" || len(scratch.parents) != 0 {
		t.Fatalf("corrupt tail leaked state: entry=%+v err=%v parents=%v", e, err, scratch.parents)
	}
}

func TestMFTDoubleBufferedScanAndMultiRunBinarySearch(t *testing.T) {
	// Build a 320-record synthetic NTFS MFT split across 3 non-contiguous physical
	// runs plus 1 sparse run, then scan with a small chunk size to exercise
	// double-buffered I/O + parallel decode and compare against direct decoding.
	const (
		totalRecs = 320
		recSize   = 1024
		cluster   = 1024
	)
	g := mftGeometry{Sector: 512, Cluster: cluster, Record: recSize, Start: 4, Valid: totalRecs * recSize}
	disk := make([]byte, 512*cluster)

	// Run 0: VCN 0..99   -> LCN 4..103   (100 records)
	// Run 1: VCN 100..119 -> Sparse      (20 zeroed records)
	// Run 2: VCN 120..219 -> LCN 300..399 (100 records)
	// Run 3: VCN 220..319 -> LCN 150..249 (100 records)
	// Encode runlist for $MFT record 0:
	//   run0: len=100, lcn delta=+4   -> 0x11, 100, 4
	//   run1: len=20,  sparse         -> 0x01, 20
	//   run2: len=100, lcn delta=+296 (0x0128) -> 0x21, 100, 0x28, 0x01
	//   run3: len=100, lcn delta=-150 (0xff6a) -> 0x21, 100, 0x6a, 0xff
	//   end:  0x00
	runBytes := []byte{
		0x11, 100, 4,
		0x01, 20,
		0x21, 100, 0x28, 0x01,
		0x21, 100, 0x6a, 0xff,
		0x00,
	}
	want := make([]MFTEntry, totalRecs)
	writeRec := func(vcn int, raw []byte) {
		var lcn int
		switch {
		case vcn < 100:
			lcn = 4 + vcn
		case vcn < 120:
			return // sparse hole
		case vcn < 220:
			lcn = 300 + (vcn - 120)
		default:
			lcn = 150 + (vcn - 220)
		}
		copy(disk[lcn*cluster:], mftTestProtect(raw))
		fixed := bytes.Clone(raw)
		if decoded, err := mftDecodeRecord(fixed); err == nil {
			want[vcn] = decoded
		}
	}

	writeRec(0, mftTestRecord(0, false, mftTestName(5, "$MFT", 1), mftTestData(0, g.Valid, runBytes)))
	writeRec(5, mftTestRecord(0, true, mftTestName(5, ".", 1)))
	writeRec(6, mftTestRecord(0, true, mftTestName(5, "dirA", 1)))
	writeRec(7, mftTestRecord(0, true, mftTestName(5, "dirB", 1)))
	for i := 8; i < totalRecs; i++ {
		if i >= 100 && i < 120 {
			continue // sparse hole stays zero
		}
		switch i % 5 {
		case 0:
			// Unused record
			u := mftTestRecord(0, false)
			mftLE.PutUint16(u[22:], 0)
			writeRec(i, u)
		case 1:
			// Hardlinked file with 2 distinct parents
			writeRec(i, mftTestRecord(0, false,
				mftTestName(6, "hardlink.dat", 1),
				mftTestName(7, "hardlink.dat", 1),
				mftTestResident(0x80, []byte("12345")),
			))
		case 2:
			// Extension record pointing to record 9
			writeRec(i, mftTestRecord(9, false,
				mftTestName(7, "ext.dat", 1),
				mftTestResident(0x80, []byte("ext")),
			))
		default:
			// Normal single-parent file
			writeRec(i, mftTestRecord(0, false,
				mftTestName(6, "file.bin", 1),
				mftTestResident(0x80, []byte("ok")),
			))
		}
	}

	// Test both small multi-chunk (4 recs/chunk = 80 pipelined chunks) and
	// parallel-worker multi-chunk (160 recs/chunk = 2 pipelined chunks with >=128 recs each).
	for _, chunkBytes := range []uint64{4 * recSize, 160 * recSize} {
		got, err := mftScanReaderWithChunk(context.Background(), bytes.NewReader(disk), VolumeFromDriveLetter('E'), g, chunkBytes)
		if err != nil {
			t.Fatalf("chunkBytes=%d scan failed: %v", chunkBytes, err)
		}
		if got.RecordsExpected != totalRecs || len(got.Entries) != totalRecs || got.BytesRead != totalRecs*recSize {
			t.Fatalf("chunkBytes=%d counts mismatch: len=%d expected=%d bytes=%d", chunkBytes, len(got.Entries), got.RecordsExpected, got.BytesRead)
		}
		if !reflect.DeepEqual(got.Entries, want) {
			for i := range want {
				if !reflect.DeepEqual(got.Entries[i], want[i]) {
					t.Fatalf("chunkBytes=%d entry %d mismatch:\ngot:  %+v\nwant: %+v", chunkBytes, i, got.Entries[i], want[i])
				}
			}
		}
	}

	// Cancellation mid-pipeline must stop cleanly and return context.Canceled without racing.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads := 0
	cancelAfter := mftTestReadFunc(func(p []byte, off int64) (int, error) {
		reads++
		if reads == 5 {
			cancel()
		}
		return bytes.NewReader(disk).ReadAt(p, off)
	})
	if _, err := mftScanReaderWithChunk(ctx, cancelAfter, VolumeFromDriveLetter('E'), g, 4*recSize); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-pipeline cancel err = %v, want context.Canceled", err)
	}

	// Mid-pipeline read error must wait for in-flight parser and return the read error cleanly.
	boom := errors.New("simulated disk io error")
	errReads := 0
	failAfter := mftTestReadFunc(func(p []byte, off int64) (int, error) {
		errReads++
		if errReads == 5 {
			return 0, boom
		}
		return bytes.NewReader(disk).ReadAt(p, off)
	})
	if _, err := mftScanReaderWithChunk(context.Background(), failAfter, VolumeFromDriveLetter('E'), g, 4*recSize); !errors.Is(err, boom) {
		t.Fatalf("mid-pipeline error = %v, want %v", err, boom)
	}
}

type mftTestReadFunc func(p []byte, off int64) (int, error)

func (f mftTestReadFunc) ReadAt(p []byte, off int64) (int, error) { return f(p, off) }
