//go:build !windows

package cleaner

import (
	"os"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// IsLink reports whether md represents a link or reparse point.
func IsLink(md os.FileInfo) bool {
	return platform.DevEnvStorageIsReparse(md)
}
