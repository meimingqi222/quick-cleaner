package platform

import (
	"testing"
)

func TestAppxValidationAndParsing(t *testing.T) {
	for _, valid := range []string{
		"Microsoft.WindowsCalculator_11.2607.0.0_x64__8wekyb3d8bbwe",
		"123VendorExample.SampleApp_2.0.99.0_x64__abcdefgh12345",
		"com.example.demo.windows_1.2.3.4_x64__abc123def4567",
	} {
		if !ValidAppxPackageFullName(valid) {
			t.Fatalf("expected valid PackageFullName: %q", valid)
		}
	}
	for _, invalid := range []string{
		"",
		"short",
		"no_enough_parts_here",
		"Foo_1.0.0.0_x64__abc; calc.exe",
		"Foo_1.0.0.0_x64__abc' -or 1",
		`Foo_1.0.0.0_x64__abc\..\bar`,
		"Foo 1.0_1.0.0.0_x64__abc",
	} {
		if ValidAppxPackageFullName(invalid) {
			t.Fatalf("expected invalid PackageFullName to be rejected: %q", invalid)
		}
	}

	if got := appxFileURIToPath("file:///C:/Program%20Files/WindowsApps/App/Logo.png"); got != `C:\Program Files\WindowsApps\App\Logo.png` {
		t.Fatalf("unexpected file URI conversion: %q", got)
	}
	if got := appxFileURIToPath("https://example.com/icon.png"); got != "" {
		t.Fatalf("remote URI must be rejected: %q", got)
	}

	if got := appxCleanPublisher(`CN="Microsoft Corporation", O=Microsoft Corporation, L=Redmond`); got != "Microsoft Corporation" {
		t.Fatalf("unexpected cleaned publisher: %q", got)
	}

	vis, ext := appxManifestHasVisibleApp([]byte(`<Package><Applications><Application><uap:VisualElements DisplayName="App"/></Application></Applications></Package>`))
	if !vis || ext {
		t.Fatalf("expected visible non-external manifest, got vis=%v ext=%v", vis, ext)
	}
	vis, ext = appxManifestHasVisibleApp([]byte(`<Package><Properties><uap10:AllowExternalContent>true</uap10:AllowExternalContent></Properties><Applications><Application><uap:VisualElements AppListEntry="none"/></Application></Applications></Package>`))
	if vis || !ext {
		t.Fatalf("expected hidden external manifest, got vis=%v ext=%v", vis, ext)
	}

	base := appxPackageInfo{
		Name:            "Vendor.SampleApp",
		FullName:        "Vendor.SampleApp_2.3.4.0_x64__abcdefgh12345",
		FamilyName:      "Vendor.SampleApp_abcdefgh12345",
		Version:         "2.3.4.0",
		DisplayName:     "Sample App",
		Publisher:       "Vendor Inc.",
		InstallLocation: `C:\Program Files\WindowsApps\Vendor.SampleApp_2.3.4.0_x64__abcdefgh12345`,
		LogoPath:        `C:\Program Files\WindowsApps\Vendor.SampleApp_2.3.4.0_x64__abcdefgh12345\Logo.png`,
		InstalledTicks:  133800000000000000,
		SignatureKind:   appxSigStore,
		HasAppListEntry: true,
	}
	rec, ok := appxRecordFromInfo(base, `C:\Windows`)
	if !ok {
		t.Fatal("expected valid Store app record")
	}
	if rec.ID != "appx:"+base.FullName || rec.RegistryRoot != "SystemApp" || rec.RegistrySubpath != base.FullName || rec.PackageFamilyName != base.FamilyName {
		t.Fatalf("unexpected record identity: %+v", rec)
	}
	if rec.InstallDate == nil || len(*rec.InstallDate) != 8 {
		t.Fatalf("expected YYYYMMDD install date, got %v", rec.InstallDate)
	}

	for name, mutate := range map[string]func(*appxPackageInfo){
		"framework":      func(i *appxPackageInfo) { i.IsFramework = true },
		"resource":       func(i *appxPackageInfo) { i.IsResourcePackage = true },
		"optional":       func(i *appxPackageInfo) { i.IsOptional = true },
		"systemSig":      func(i *appxPackageInfo) { i.SignatureKind = appxSigSystem },
		"externalSparse": func(i *appxPackageInfo) { i.HasExternalPath = true },
		"noAppListEntry": func(i *appxPackageInfo) { i.HasAppListEntry = false },
		"windowsStore":   func(i *appxPackageInfo) { i.Name = "Microsoft.WindowsStore" },
		"appInstaller":   func(i *appxPackageInfo) { i.Name = "Microsoft.DesktopAppInstaller" },
		"secHealthUI":    func(i *appxPackageInfo) { i.Name = "Microsoft.SecHealthUI" },
		"systemAppsPath": func(i *appxPackageInfo) { i.InstallLocation = `C:\Windows\SystemApps\Something` },
	} {
		cand := base
		mutate(&cand)
		if _, ok := appxRecordFromInfo(cand, `C:\Windows`); ok {
			t.Fatalf("filter %s should have rejected package", name)
		}
	}
}

func TestAppxLogoURIPreservesLiteralEscapes(t *testing.T) {
	if got := appxFileURIToPath("file:///C:/Apps/100%2520/Logo.png"); got != `C:\Apps\100%20\Logo.png` {
		t.Fatalf("logo path decoded twice: %q", got)
	}
	if got := appxFileURIToPath("file://server/share/Logo.png"); got != "" {
		t.Fatal("remote logo treated as a local path")
	}
}
