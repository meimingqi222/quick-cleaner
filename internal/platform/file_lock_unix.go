//go:build unix

package platform

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// FileLock holds an exclusive advisory flock on a lock file.
type FileLock struct {
	mu   sync.Mutex
	file *os.File
}

// Close releases the exclusive flock and closes the underlying file.
func (l *FileLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return f.Close()
}

// IsFileLockContention reports whether err indicates an active OS file lock
// or sharing conflict.
func IsFileLockContention(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

// AcquireFileLock attempts a non-blocking exclusive lock on path, creating
// parent directories as needed. It returns (nil, false, nil) when another
// open file description already holds the lock.
func AcquireFileLock(path string) (*FileLock, bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if IsFileLockContention(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &FileLock{file: f}, true, nil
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

// IsFileLocked reports whether another open file description currently holds
// an exclusive advisory flock on path. Missing files return false; unreadable
// existing lock files fail closed and report true.
func IsFileLocked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return !os.IsNotExist(err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return true
		}
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
