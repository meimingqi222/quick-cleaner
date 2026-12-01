//go:build windows

package platform

import (
	"context"
	"testing"
)

func TestReadWindowsStoreAppsAndPresence(t *testing.T) {
	apps := ReadWindowsStoreApps(context.Background())
	if len(apps) == 0 {
		t.Skip("no removable Microsoft Store apps detected on this host")
	}
	withIcons := 0
	for _, a := range apps {
		if a.RegistryRoot != "SystemApp" || !ValidAppxPackageFullName(a.RegistrySubpath) {
			t.Fatalf("unexpected Store app record: %+v", a)
		}
		if appxProtectedPackageName(a.Name) {
			t.Fatalf("protected system package leaked: %+v", a)
		}
		if a.Version == "" || a.Version == "0.0.0.0" {
			t.Fatalf("unexpected Store app version for %s: %q", a.Name, a.Version)
		}
		if a.DisplayIcon != nil && len(AppIconPNG(*a.DisplayIcon)) > 0 {
			withIcons++
		}
	}
	if withIcons == 0 {
		t.Fatalf("expected at least one Store app icon to decode via AppIconPNG out of %d apps", len(apps))
	}
	first := apps[0]
	if !WindowsStoreAppPresent(first.RegistrySubpath) {
		t.Fatalf("expected installed Store package to be present: %s", first.RegistrySubpath)
	}
	if WindowsStoreAppPresent("NonExistent.QuickCleanerTest_1.0.0.0_x64__8wekyb3d8bbwe") {
		t.Fatal("missing Store package reported as present")
	}
	if !WindowsStoreAppPresent("invalid package name") {
		t.Fatal("invalid package name must fail conservatively as present")
	}
}
