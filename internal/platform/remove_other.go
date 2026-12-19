//go:build !windows

package platform

import (
	"errors"
	"os"
)

// ErrIdentityChanged reports that the file at the path no longer matches the
// size/mtime captured before deletion. The file is kept.
var ErrIdentityChanged = errors.New("platform: file identity changed before delete")

// RemoveFileExclusive is a plain unlink here: POSIX has no share modes, so
// occupancy stays a target-level gate on these platforms.
func RemoveFileExclusive(path string) error { return os.Remove(path) }

// RemoveFileExclusiveVerified compares size/mtime against the captured
// identity (one stat, same evidence as the old bindings recheck) and only
// then unlinks. A mismatch returns ErrIdentityChanged and keeps the file.
func RemoveFileExclusiveVerified(path string, size, mtimeSeconds int64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Size() != size || info.ModTime().Unix() != mtimeSeconds {
		return ErrIdentityChanged
	}
	return os.Remove(path)
}
