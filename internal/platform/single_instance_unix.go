//go:build unix

package platform

import (
	"os"
	"path/filepath"
	"sync"
)

var (
	unixInstanceMu   sync.Mutex
	unixInstanceLock *FileLock
)

func unixInstanceLockPath() (string, bool) {
	if dir := os.Getenv("QC_TEST_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "instance.lock"), true
	}
	data, ok := UserDataDir()
	if !ok || data == "" {
		return "", false
	}
	return filepath.Join(data, "QuickCleaner", "instance.lock"), true
}

// InstanceRunning reports whether another process currently holds the data-dir
// instance lock.
func InstanceRunning() bool {
	path, ok := unixInstanceLockPath()
	if !ok {
		return false
	}
	return IsFileLocked(path)
}

// AcquireInstance acquires an exclusive file lock in the QuickCleaner data
// directory so differently-signed builds (for example a signed .app bundle and
// `go run ./cmd/quick-cleaner`) cannot run simultaneously on the same cache.
// Unwritable environments fail open, matching Windows.
func AcquireInstance() bool {
	path, ok := unixInstanceLockPath()
	if !ok {
		return true
	}
	lock, acquired, err := AcquireFileLock(path)
	if err != nil {
		return true
	}
	if !acquired {
		return false
	}
	unixInstanceMu.Lock()
	defer unixInstanceMu.Unlock()
	if unixInstanceLock != nil {
		// Another call in this process already owns the instance slot.
		_ = lock.Close()
		return false
	}
	unixInstanceLock = lock
	return true
}

// ReleaseInstance releases the exclusive data-dir instance lock held by this
// process, allowing an updated copy to take over during relaunch.
func ReleaseInstance() {
	unixInstanceMu.Lock()
	lock := unixInstanceLock
	unixInstanceLock = nil
	unixInstanceMu.Unlock()
	if lock != nil {
		_ = lock.Close()
	}
}

func WakeRunningInstance() bool { return false }
func OnInstanceWake(func())     {}
