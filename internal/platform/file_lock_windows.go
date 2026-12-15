//go:build windows

package platform

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// FileLock holds an exclusive Windows file handle on a lock file.
type FileLock struct {
	mu     sync.Mutex
	handle syscall.Handle
}

// Close releases the exclusive handle.
func (l *FileLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == 0 || l.handle == syscall.InvalidHandle {
		return nil
	}
	h := l.handle
	l.handle = 0
	return syscall.CloseHandle(h)
}

// IsFileLockContention reports whether err indicates an active OS file lock
// or exclusive-open sharing conflict.
func IsFileLockContention(err error) bool {
	return errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33))
}

// AcquireFileLock attempts a non-blocking exclusive open on path, creating
// parent directories as needed. It returns (nil, false, nil) when another
// process holds a conflicting handle.
func AcquireFileLock(path string) (*FileLock, bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if IsFileLockContention(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &FileLock{handle: h}, true, nil
}

// LockFileWait polls AcquireFileLock until the lock is acquired or timeout elapses.
func LockFileWait(path string, timeout time.Duration) (*FileLock, error) {
	deadline := time.Now().Add(timeout)
	for {
		lock, ok, err := AcquireFileLock(path)
		if err != nil {
			return nil, err
		}
		if ok {
			return lock, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("file lock timeout")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// IsFileLocked reports whether another process currently holds a handle or
// lock that prevents exclusive access to path. Missing files return false;
// unreadable or sharing-violated existing lock files fail closed and report true.
func IsFileLocked(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
			return false
		}
		return true
	}
	_ = syscall.CloseHandle(h)
	return false
}
