package platform

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMacSupplementEmbeddedOwnersFindsMismatchedBundleID(t *testing.T) {
	root := t.TempDir()
	makeBundle := func(rel, infoPlist, exeName string, exeBytes []byte) string {
		t.Helper()
		bundle := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Join(bundle, "Contents", "MacOS"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(infoPlist), 0o600); err != nil {
			t.Fatal(err)
		}
		if exeName != "" {
			if err := os.WriteFile(filepath.Join(bundle, "Contents", "MacOS", exeName), exeBytes, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return bundle
	}

	// Simulate a Tauri/Rust binary whose runtime identifier is packed directly
	// between non-null-terminated string literals and straddles a chunk boundary.
	padding := bytes.Repeat([]byte("x"), macEmbeddedChunkBytes-10)
	orcaBin := append(padding, []byte("fallback directcom.OrcaTerm-Desktop.appdefault-src")...)
	orcaPath := makeBundle("Applications/OrcaTerm.app", "com.orcaterm.app", "OrcaTerm", orcaBin)

	// Simulate an app with an embedded helper XPC whose Info.plist declares a
	// different bundle ID.
	helperApp := makeBundle("Applications/WidgetBox.app", "com.widgetbox.main", "WidgetBox", []byte("plain binary"))
	xpcPlist := filepath.Join(helperApp, "Contents", "XPCServices", "Sync.xpc", "Contents", "Info.plist")
	if err := os.MkdirAll(filepath.Dir(xpcPlist), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(xpcPlist, []byte(`<string>com.widgetbox-sync.xpc</string>`), 0o600); err != nil {
		t.Fatal(err)
	}

	bundles := []macInstalledBundle{
		{Path: orcaPath, BundleID: "com.orcaterm.app"},
		{Path: helperApp, BundleID: "com.widgetbox.main"},
	}
	installed := map[string]struct{}{
		"com.orcaterm.app":   {},
		"com.widgetbox.main": {},
	}
	candidates := []string{
		"com.orcaterm-desktop.app", // embedded in OrcaTerm executable across chunk boundary
		"com.orcaterm-legacy.app",  // shares token with OrcaTerm, but NOT embedded in binary
		"com.widgetbox-sync.xpc",   // embedded in nested XPC Info.plist
		"com.wuziqi.senplayer",     // completely unrelated uninstalled app
	}

	macSupplementEmbeddedOwners(context.Background(), candidates, installed, bundles, macEmbeddedTotalBudget)

	if _, ok := installed["com.orcaterm-desktop.app"]; !ok {
		t.Fatal("embedded executable identifier com.orcaterm-desktop.app was not credited")
	}
	if _, ok := installed["com.widgetbox-sync.xpc"]; !ok {
		t.Fatal("nested helper identifier com.widgetbox-sync.xpc was not credited")
	}
	if _, ok := installed["com.orcaterm-legacy.app"]; ok {
		t.Fatal("unreferenced sibling identifier was credited by token overlap alone")
	}
	if _, ok := installed["com.wuziqi.senplayer"]; ok {
		t.Fatal("unrelated uninstalled identifier was credited")
	}
}

func TestMacCollectInstalledBundlesExcludesTrashCachesAndDiskImages(t *testing.T) {
	home := t.TempDir()
	makeBundle := func(rel string) string {
		t.Helper()
		bundle := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Join(bundle, "Contents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte("plist"), 0o600); err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	live := makeBundle("Applications/OrcaTerm.app")
	trashed := makeBundle(".Trash/OrcaTerm.app")
	cached := makeBundle("Library/Caches/OrcaTerm.app")
	dmg := makeBundle("Volumes/OrcaTerm/OrcaTerm.app")

	diskImage := func(path string) (bool, bool) {
		resolved, _ := filepath.EvalSymlinks(dmg)
		return path == dmg || (resolved != "" && path == resolved), true
	}
	records := map[string][]string{
		"com.orcaterm.app": {live, trashed, cached, dmg},
	}
	bundles := macCollectInstalledBundles(context.Background(), home, records, diskImage)
	resolvedLive, _ := filepath.EvalSymlinks(live)
	foundLive := false
	for _, b := range bundles {
		if b.Path == live || (resolvedLive != "" && b.Path == resolvedLive) {
			foundLive = true
			if b.BundleID != "com.orcaterm.app" {
				t.Fatalf("unexpected bundle id: %q", b.BundleID)
			}
			continue
		}
		for _, forbidden := range []string{trashed, cached, dmg} {
			resolvedForbidden, _ := filepath.EvalSymlinks(forbidden)
			if b.Path == forbidden || (resolvedForbidden != "" && b.Path == resolvedForbidden) {
				t.Fatalf("non-installed bundle admitted: %s", b.Path)
			}
		}
	}
	if !foundLive {
		t.Fatalf("live bundle %s missing from collected bundles: %+v", live, bundles)
	}
}
