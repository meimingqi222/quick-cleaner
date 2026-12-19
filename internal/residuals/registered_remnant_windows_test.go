package residuals

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRegisteredRemnantReview(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "Example")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := "\"" + filepath.Join(dir, "Uninstall Example.exe") + "\" /allusers"
	icon := filepath.Join(dir, "uninstallerIcon.ico")
	a := InstalledApp{Name: "Example", RegistryRoot: AppHKLM, RegistrySubpath: "Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\Example", UninstallString: &cmd, DisplayIcon: &icon}
	if got := remnantDirectory(a); got != dir {
		t.Fatalf("directory=%q", got)
	}
	bad := a
	bad.IsSystemComponent = true
	if remnantDirectory(bad) != "" {
		t.Fatal("system component")
	}
	bad = a
	other := filepath.Join(t.TempDir(), "example.exe")
	bad.DisplayIcon = &other
	if remnantDirectory(bad) != "" {
		t.Fatal("conflicting owner")
	}
	if err := os.WriteFile(filepath.Join(dir, "extension.DLL"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !onlyLibraryRemnants(ctx, dir) || remnantRegistrationReady(dir) || remnantRegistrationReady("") {
		t.Fatal("shell extension blocked review")
	}
	folder := CertainResidual(ResidualKind{Type: ResidualDirectory, Path: dir}, ResidualInstallDir)
	key := CertainResidual(ResidualKind{Type: ResidualRegistryKey, Path: a.RegistrySubpath, Root: a.RegistryRoot}, ResidualUninstallEntry)
	wrong := key
	wrong.Kind.Root = AppHKCU
	data := CertainResidual(ResidualKind{Type: ResidualDirectory, Path: t.TempDir()}, ResidualCacheDir)
	items, ok := reviewedRemnants(a, dir, []ResidualItem{wrong, key, data, folder})
	if !ok || len(items) != 2 || items[0].Kind != folder.Kind || items[1].Kind != key.Kind || !registeredSelectionMatches(a, dir, items) || len((ResidualScanResult{Items: items}).DefaultSelection()) != 0 {
		t.Fatalf("review=%+v", items)
	}
	if _, ok := reviewedRemnants(a, dir, []ResidualItem{key}); ok {
		t.Fatal("folder not frozen")
	}
	bad = a
	bad.Version = "new"
	if registeredSelectionMatches(bad, dir, items) || registeredSelectionMatches(a, dir, append(items, data)) {
		t.Fatal("changed owner or expanded selection")
	}
	trash := t.TempDir()
	native := windowsCleanFixtureNative(t, trash)
	removed := false
	native.absent = func(ResidualKind) (bool, bool) { return removed, true }
	native.remove = func(ResidualKind) error {
		if !remnantRegistrationReady(dir) {
			return os.ErrPermission
		}
		removed = true
		return nil
	}
	native.pending = func() []uint16 { return windowsCleanFixturePending(dir) }
	cleanWindowsResidualsWith(ctx, items, nil, native)
	if removed {
		t.Fatal("registration removed while directory locked")
	}
	native.pending = func() []uint16 { return nil }
	report := cleanWindowsResidualsWith(ctx, items, nil, native)
	if _, err := os.Stat(filepath.Join(trash, "Example", "extension.DLL")); err != nil || !removed || len(report.Failed) != 0 {
		t.Fatalf("retry: recycled file error=%v registration removed=%v failures=%v", err, removed, report.Failed)
	}
	if got, ok := reviewedRemnants(a, dir, []ResidualItem{key}); !remnantRegistrationReady(dir) || !ok || len(got) != 1 || !got[0].IsRegisteredRemnant() {
		t.Fatal("retry after folder removal")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if registeredSelectionMatches(a, dir, items) {
		t.Fatal("replaced folder")
	}
}

func TestRegisteredRemnantVeto(t *testing.T) {
	for _, name := range []string{"app.exe", "data.db", "unins000.exe", "junction"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if name == "junction" {
				if b, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", path, t.TempDir()).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, b)
				}
			} else if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if onlyLibraryRemnants(context.Background(), dir) {
				t.Fatalf("accepted %s", name)
			}
		})
	}
}
