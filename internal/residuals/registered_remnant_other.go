//go:build !windows

package residuals

import "context"

func registeredPayloadGone(InstalledApp) bool { return false }
func ReviewRegisteredRemnants(context.Context, InstalledApp, []ResidualItem) ([]ResidualItem, bool) {
	return nil, false
}
