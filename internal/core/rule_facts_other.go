//go:build !windows

package core

import (
	"os"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func ruleEvidenceLink(md os.FileInfo) bool {
	return platform.DevEnvStorageIsReparse(md)
}
