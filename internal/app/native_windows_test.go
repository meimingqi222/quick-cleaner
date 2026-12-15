package app

import (
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func TestSuiteResidualCleanupBlockedWhileFamilyProductsRegistered(t *testing.T) {
	suite := &residuals.SuiteInstallation{Products: []residuals.SuiteProduct{{
		Product: platform.MSIProduct{ProductCode: "{SHARED}"}, Role: residuals.SuiteProductShared,
	}}}
	if suiteResidualCleanupAllowed(suite, true, func(string) bool { return false }) {
		t.Fatal("registered suite family products must block file deletion even when the suite row has no core products")
	}
	if !suiteResidualCleanupAllowed(suite, false, func(string) bool { return false }) {
		t.Fatal("absent family products and remaining shared runtimes must not block residual cleanup")
	}
}

func TestStoreResidualsFollowPackageFamilyAcrossVersions(t *testing.T) {
	const family = "Example.App_8wekyb3d8bbwe"
	app := residuals.InstalledApp{RegistryRoot: residuals.AppSystem, RegistrySubpath: "Example.App_1.0.0.0_x64__8wekyb3d8bbwe", PackageFamilyName: family}
	if storeResidualsAllowed(app, func(id string) bool { return id == family }) {
		t.Fatal("allowed cleanup while a newer version owns the same package family")
	}
	if !storeResidualsAllowed(app, func(string) bool { return false }) {
		t.Fatal("confirmed absent family must allow cleanup")
	}
	app.PackageFamilyName = "Other.App_8wekyb3d8bbwe"
	if storeResidualsAllowed(app, func(string) bool { return false }) {
		t.Fatal("inconsistent family identity authorized cleanup")
	}
}
