package cleaner

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func setCreationTime(t *testing.T, path string, stamp time.Time) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	ft := windows.NsecToFiletime(stamp.UnixNano())
	if err := windows.SetFileTime(h, &ft, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTempAgeKeepsFreshFileWithRestoredOldMtime(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-24 * time.Hour)
	extracted := filepath.Join(root, "setup", "payload.dll")
	if err := os.MkdirAll(filepath.Dir(extracted), 0700); err != nil {
		t.Fatal(err)
	}
	identityWrite(t, extracted, "fixture")
	old := cutoff.Add(-365 * 24 * time.Hour)
	if err := os.Chtimes(extracted, old, old); err != nil {
		t.Fatal(err)
	}
	p := NewCleanProgress(1, 0)
	cleanContentsBefore(root, p, cutoff.Unix(), func(string, CleanResult) {})
	if _, err := os.Stat(extracted); err != nil {
		t.Fatal("file created after the cutoff was deleted by its restored mtime:", err)
	}
}
