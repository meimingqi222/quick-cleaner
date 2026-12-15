//go:build unix

package platform

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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

func TestAcquireFileLockContentionAndUnixSingleInstance(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "nested", "index.lock")
	first, ok, err := AcquireFileLock(lockPath)
	if err != nil || !ok || first == nil {
		t.Fatalf("first AcquireFileLock failed: ok=%v err=%v", ok, err)
	}
	if _, ok2, err2 := AcquireFileLock(lockPath); err2 != nil || ok2 {
		t.Fatalf("second AcquireFileLock bypassed active lock: ok=%v err=%v", ok2, err2)
	}
	if _, err := LockFileWait(lockPath, 60*time.Millisecond); err == nil {
		t.Fatal("LockFileWait unexpectedly succeeded while lock held")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, ok, err := AcquireFileLock(lockPath)
	if err != nil || !ok || third == nil {
		t.Fatalf("re-acquire after Close failed: ok=%v err=%v", ok, err)
	}
	_ = third.Close()

	cfgDir := t.TempDir()
	t.Setenv("QC_TEST_CONFIG_DIR", cfgDir)
	t.Cleanup(ReleaseInstance)
	if InstanceRunning() {
		t.Fatal("fresh config dir reported running instance")
	}
	if !AcquireInstance() {
		t.Fatal("first AcquireInstance failed")
	}
	if !InstanceRunning() {
		t.Fatal("InstanceRunning returned false while instance lock held")
	}
	if AcquireInstance() {
		t.Fatal("second AcquireInstance succeeded while lock held")
	}
	ReleaseInstance()
	if InstanceRunning() {
		t.Fatal("InstanceRunning stayed true after ReleaseInstance")
	}
	if !AcquireInstance() {
		t.Fatal("re-acquire after ReleaseInstance failed")
	}
}
