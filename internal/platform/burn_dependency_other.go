//go:build !windows

package platform

import "context"

func ReadBurnDependencyProviders(context.Context) []BurnDependencyProvider { return nil }
