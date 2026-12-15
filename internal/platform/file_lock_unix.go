//go:build unix

package platform

import (
	"errors"
	"os"
	"syscall"
)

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
