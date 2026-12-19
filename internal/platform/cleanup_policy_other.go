//go:build !windows

package platform

func ProbeCleanupTree(root string, project bool, cancelled func() bool) (bool, bool, bool) {
	busy, known := IsOpen(root)
	return busy, known, false
}

func UpdateCacheIdle() bool { return false }

func SystemWindowsDirectory() string { return "" }

func LongCleanupPath(path string) (string, bool) { return path, true }
