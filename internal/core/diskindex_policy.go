package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func init() {
	diskindex.SetPolicy(diskindex.Policy{
		IsProtected:    cleaner.IsProtected,
		WhitelistPaths: cleaner.CurrentWhitelist,
		WindowsDir:     cleaner.WindowsSystemDir,
		ReleaseMemory:  ReleaseMemoryToOS,
	})
}
