package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"
)

func TestFSEventNativeCallback(t *testing.T) {
	if unsafe.Sizeof(fseventContext{}) != 40 || unsafe.Offsetof(fseventContext{}.Info) != 8 {
		t.Fatal("FSEventStreamContext ABI mismatch")
	}
	c := &fseventCollector{root: "/"}
	handle := uintptr(fseventSequence.Add(1))
	fseventHandles.Store(handle, c)
	defer fseventHandles.Delete(handle)
	name := append([]byte("/Library/FSEventFixture"), 0)
	invalidUTF8 := []byte{'/', 0xff, 0}
	paths := []*byte{&name[0], &invalidUTF8[0], nil}
	flags := []uint32{0x01, 0, 0x10}
	ids := []uint64{11, 12, 13}
	receiveFSEvents(0, handle, 3, unsafe.Pointer(&paths[0]), &flags[0], &ids[0])
	got, err := c.changes(10, 13, "", nil, 0)
	if err != nil || !c.historyDone || c.maxID != 13 || got.RawEventCount != 1 || len(got.MustRescan) != 1 || got.MustRescan[0] != "/Library/FSEventFixture" {
		t.Fatalf("native callback lost flags/IDs or accepted invalid UTF-8: %+v, %+v, %v", c, got, err)
	}
}

func TestFSEventNativeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadFSEventChanges(ctx, t.TempDir(), 1, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel before native initialization: %v", err)
	}
	id, err := CurrentFSEventID()
	if err != nil || id == 0 {
		t.Fatalf("current native FSEvents ID: %d, %v", id, err)
	}
	if changes, err := ReadFSEventChanges(context.Background(), t.TempDir(), id, ""); err != nil || changes == nil {
		t.Fatalf("replay from current event ID: %+v, %v", changes, err)
	}
}

func TestFSEventNativeQuietVolumeAdvancesWatermark(t *testing.T) {
	quietDir := t.TempDir()
	otherDir := t.TempDir()
	// Wait for quietDir's mkdir event to flush into fseventsd, then take a baseline.
	if err := os.WriteFile(filepath.Join(otherDir, "settle"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	before, err := CurrentFSEventID()
	if err != nil || before == 0 {
		t.Fatalf("baseline event ID: %d, %v", before, err)
	}
	// Advance the global FSEvents journal outside quietDir.
	if err := os.WriteFile(filepath.Join(otherDir, "bump"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var after uint64
	for time.Now().Before(deadline) {
		after, err = CurrentFSEventID()
		if err == nil && after > before {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after <= before {
		t.Skipf("global FSEvents ID did not advance during test window (before=%d after=%d)", before, after)
	}
	changes, err := ReadFSEventChanges(context.Background(), quietDir, before, "")
	if err != nil {
		t.Fatalf("ReadFSEventChanges failed: %v", err)
	}
	if changes.Incomplete || changes.RawEventCount != 0 || len(changes.Paths) != 0 {
		t.Fatalf("expected clean empty replay on quiet dir, got %+v", changes)
	}
	if changes.LastEventID < after {
		t.Fatalf("quiet volume watermark did not advance: before=%d after=%d got=%d", before, after, changes.LastEventID)
	}
}
