package app

import (
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func TestSuiteResidualCleanupBlockedWhileFamilyProductsRegistered(t *testing.T) {
	suite := &core.SuiteInstallation{Products: []core.SuiteProduct{{
		Product: platform.MSIProduct{ProductCode: "{SHARED}"}, Role: core.SuiteProductShared,
	}}}
	if suiteResidualCleanupAllowed(suite, true, func(string) bool { return false }) {
		t.Fatal("registered suite family products must block file deletion even when the suite row has no core products")
	}
	if !suiteResidualCleanupAllowed(suite, false, func(string) bool { return false }) {
		t.Fatal("absent family products and remaining shared runtimes must not block residual cleanup")
	}
}
