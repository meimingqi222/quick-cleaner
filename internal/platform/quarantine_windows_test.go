package platform

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// An Explorer shell extension stays mapped after its uninstaller exits. The
// mapped DLL must leave the folder by rename (and be queued for reboot), while
// an unmapped DLL stays for the ordinary recycle.
func TestMappedImageLeavesFolderForRebootDeletion(t *testing.T) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(sys, "version.dll"))
	if err != nil {
		t.Skip("no fixture DLL:", err)
	}
	dir := filepath.Join(t.TempDir(), "zspace")
	sdk := filepath.Join(dir, "resources", "sdk")
	if err := os.MkdirAll(sdk, 0o700); err != nil {
		t.Fatal(err)
	}
	loaded, idle := filepath.Join(sdk, "qcoverlay.dll"), filepath.Join(sdk, "qcthumb.dll")
	for _, p := range []string{loaded, idle} {
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h, err := windows.LoadLibraryEx(loaded, 0, windows.LOAD_LIBRARY_AS_IMAGE_RESOURCE)
	if err != nil {
		h, err = windows.LoadLibrary(loaded)
	}
	if err != nil {
		t.Skip("cannot map fixture:", err)
	}
	if p, _ := windows.UTF16PtrFromString(loaded); !isMappedImageInUse(p) {
		windows.FreeLibrary(h)
		t.Skip("fixture mapping is not detectable as in use on this system")
	}
	box := filepath.Join(filepath.Dir(dir), "box")
	if err := os.Mkdir(box, 0o700); err != nil {
		t.Fatal(err)
	}
	var queued []string
	n, err := moveMappedImages(dir, func(string) (string, error) { return box, nil }, func(p string) { queued = append(queued, p) })
	if err != nil || n != 1 {
		windows.FreeLibrary(h)
		t.Fatalf("moved=%d err=%v", n, err)
	}
	if _, err := os.Lstat(loaded); !os.IsNotExist(err) {
		t.Fatal("mapped DLL still in the folder:", err)
	}
	if _, err := os.Lstat(idle); err != nil {
		t.Fatal("unmapped DLL must stay for the ordinary recycle:", err)
	}
	if len(queued) != 2 || filepath.Dir(queued[0]) != box || queued[1] != box {
		t.Fatalf("reboot queue %v", queued)
	}
	windows.FreeLibrary(h)
}
