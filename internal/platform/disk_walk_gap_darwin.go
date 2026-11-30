//go:build darwin

package platform

import (
	"errors"

	"golang.org/x/sys/unix"
)

// MacWalkGapRetryable reports whether a once-blocked directory is worth one
// rescan: it still exists, is a directory, is not a cloud placeholder, and
// the process can open it. Permission-denied and vanished gaps return false —
// a rescan cannot change them.
func MacWalkGapRetryable(path string) bool {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return false
	}
	if st.Flags&diskWalkDataless != 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	_ = unix.Close(fd)
	return true
}

// MacWalkGapGone reports that the gap no longer exists on disk at all — a stale
// blocked record whose nearest living ancestor may heal it by rescanning.
func MacWalkGapGone(path string) bool {
	var st unix.Stat_t
	return errors.Is(unix.Lstat(path, &st), unix.ENOENT)
}
