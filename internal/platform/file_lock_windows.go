//go:build windows

package platform

import (
	"errors"
	"syscall"
)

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
