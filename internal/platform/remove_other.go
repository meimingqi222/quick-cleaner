//go:build !windows

package platform

import (
	"errors"
	"os"
)

// ErrIdentityChanged reports that the file at the path no longer matches the
// device and inode captured before deletion. The file is kept.
var ErrIdentityChanged = errors.New("platform: file identity changed before delete")

// RemoveFileExclusive is a plain unlink here: POSIX has no share modes, so
// occupancy stays a target-level gate on these platforms.
func RemoveFileExclusive(path string) error { return os.Remove(path) }
