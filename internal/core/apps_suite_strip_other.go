//go:build !windows

package core

import "context"

func nativeSuiteStripOps(context.Context) suiteStripOps { return suiteStripOps{} }
