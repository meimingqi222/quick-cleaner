//go:build !windows

package platform

import (
	"context"
	"errors"
)

func ReadWindowsStoreApps(context.Context) []AppRecord { return nil }

func WindowsStoreAppPresent(string) bool { return false }

func UninstallWindowsStoreApp(string) (uint32, string, error) {
	return 0, "", errors.New("Windows Store uninstall is unsupported on this platform")
}
