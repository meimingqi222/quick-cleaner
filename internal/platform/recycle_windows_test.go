package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecycleRefusesPermanentFallback(t *testing.T) {
	s := new(recycleSink)
	if beforeRecycle(s, 0, 0) != abortDelete || !s.refused.Load() {
		t.Fatal("permanent delete authorized")
	}
	s = new(recycleSink)
	if beforeRecycle(s, transferRecycle, 0) != 0 || beforeRecycle(s, 0, 0) != abortDelete {
		t.Fatal("permanent retry authorized")
	}
	if afterRecycle(new(recycleSink), transferRecycle, 0, 0x270008, 1) != 0 {
		t.Fatal("valid recycle result refused")
	}
	for _, args := range [][2]uintptr{{0, 0}, {0x80070005, 1}} {
		s = new(recycleSink)
		if afterRecycle(s, transferRecycle, 0, args[0], args[1]) != abortDelete || s.recycled.Load() {
			t.Fatal(args)
		}
	}
}
func TestNativeRecycleSingleFixture(t *testing.T) {
	if os.Getenv("QC_TEST_RECYCLE_FIXTURE") != "1" {
		t.Skip("opt-in test creates one recycle bin entry")
	}
	path := filepath.Join(t.TempDir(), "QuickCleaner-test.tmp")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := MoveToTrash(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
