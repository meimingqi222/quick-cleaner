//go:build !windows && !darwin

package cli

import (
	"context"
	"errors"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func scanNative(context.Context, diskindex.VolumeID) (*diskindex.SizeTree, error) {
	return nil, errors.New("native volume analysis requires Windows or macOS; use --root for a live directory scan")
}
