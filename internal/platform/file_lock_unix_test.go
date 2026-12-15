//go:build unix

package platform

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestIsFileLockedDetectsLiveFlock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "conv.lock")
	if IsFileLocked(lockPath) {
		t.Fatal("missing lock file reported as locked")
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if IsFileLocked(lockPath) {
		t.Fatal("unlocked file reported as locked")
	}

	holder, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if !IsFileLocked(lockPath) {
		t.Fatal("exclusively flocked file reported as unlocked")
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if IsFileLocked(lockPath) {
		t.Fatal("released flock still reported as locked")
	}
}
