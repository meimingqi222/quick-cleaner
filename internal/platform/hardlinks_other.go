//go:build !windows

package platform

// FileHasCrossDirHardLinks reports whether path is a Windows cross-directory
// hard-linked file. Non-Windows scans count links per path and do not maintain
// MFT extraParents accounting.
func FileHasCrossDirHardLinks(string) (bool, bool) {
	return false, true
}

// FileHasCrossDirHardLinksDetail is the non-Windows counterpart to
// FileHasCrossDirHardLinks.
func FileHasCrossDirHardLinksDetail(string) (crossDir bool, known bool, inaccessible bool, err error) {
	return false, true, false, nil
}

// FileHasMultipleLinks is the non-Windows counterpart: non-NTFS trees never
// take the hard-link uncertainty path, so the probe is unnecessary.
func FileHasMultipleLinks(string) (bool, bool) { return false, true }
