//go:build linux || darwin

package cleaner

import (
	"os"
	"syscall"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func identityMetadata(id TargetIdentity, info os.FileInfo) (TargetIdentity, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return TargetIdentity{}, false
	}
	id.dev, id.ino = uint64(stat.Dev), stat.Ino
	return id, true
}

func captureStable(_ *TargetIdentity, _ string, _ func(string) (os.FileInfo, error)) {}

func (id TargetIdentity) recheckMetadata(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat != nil && uint64(stat.Dev) == id.dev && stat.Ino == id.ino
}

func (id TargetIdentity) removeVerified(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !id.recheckMetadata(path, info) {
		return platform.ErrIdentityChanged
	}
	return os.Remove(path)
}
