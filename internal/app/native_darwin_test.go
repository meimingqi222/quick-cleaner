package app

import (
	"context"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func TestMacAppResidualsRejectStaleHelperSelection(t *testing.T) {
	app := residuals.InstalledApp{RegistrySubpath: "com.vendor.removed"}
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory}, residuals.ResidualCacheDir).ForBundle("com.vendor.shared")
	if appResidualsAllowed(context.Background(), app, []residuals.ResidualItem{item}) {
		t.Fatal("main app absence cannot authorize cleanup of a shared helper")
	}
}
