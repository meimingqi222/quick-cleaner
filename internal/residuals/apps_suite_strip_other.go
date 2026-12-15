//go:build !windows

package residuals

import "context"

func nativeSuiteStripOps(context.Context) suiteStripOps { return suiteStripOps{} }
