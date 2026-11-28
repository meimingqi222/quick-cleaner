//go:build !windows

package platform

// FileHasCrossDirHardLinks reports whether path is a Windows cross-directory
// hard-linked file. Non-Windows scans count links per path and do not maintain
// MFT extraParents accounting.
func FileHasCrossDirHardLinks(string) (bool, bool) {
	return false, true
}
