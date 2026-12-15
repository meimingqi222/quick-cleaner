package residuals

import (
	"context"
	"errors"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWindowsResidualPublicVerificationKeepsFrozenIdentity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "residual")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	item := CertainResidual(ResidualKind{Type: ResidualFile, Path: path, Bytes: 6}, ResidualOther)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after!"), 0600); err != nil {
		t.Fatal(err)
	}
	items, err := VerifyAppResiduals(context.Background(), []ResidualItem{item})
	if err != nil || len(items) != 1 {
		t.Fatalf("verify: %v %v", items, err)
	}
	if items[0].Identity != item.Identity || items[0].Identity.Recheck(path) {
		t.Fatal("verification renewed old authority")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	items, err = VerifyAppResiduals(context.Background(), []ResidualItem{item})
	if err != nil || len(items) != 0 {
		t.Fatalf("absent target retained: %v %v", items, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanAppResiduals(ctx, InstalledApp{}); !errors.Is(err, context.Canceled) {
		t.Fatal("public scan cancellation")
	}
}

// 应用名带版本号（Windows 的 DisplayName 常见写法）时，短目录名仍必须匹配上。
// 少了这一步，%APPDATA%\MiniMax 这种真实残留会因为 7*2 < 15 被拒，界面显示 0 项。
func TestVersionedDisplayNameStillMatchesShortAppDataFolder(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	c := newWindowsResidualContext(InstalledApp{Name: "MiniMax Code 3.0.74", Publisher: "MiniMax"}, snapshot)
	if !c.matchable() {
		t.Fatalf("versioned display name is not matchable: name=%q token=%q", c.name, c.token)
	}
	if !c.matches("MiniMax") {
		t.Fatalf("short app data folder rejected: name=%q", c.name)
	}
	if c.matches("MiniMax Agent") {
		t.Fatal("a different product matched the versioned name")
	}
}

func TestResidualShortNameDropsTrailingVersion(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"MiniMax Code 3.0.74", "MiniMax Code"},
		{"7-Zip 24.08", "7-Zip"},
		{"Foo v1.2", "Foo"},
		{"MiniMax Code", "MiniMax Code"},
		{"Microsoft Visual C++ 2015 Redistributable", "Microsoft Visual C++ 2015 Redistributable"},
		{"App 2", "App 2"},
	} {
		if got := windowsResidualShortName(tc.name); got != tc.want {
			t.Fatalf("short name of %q = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Real-machine VS2012 case 2026-11-30: the version-stripped family token
// "Microsoft Visual Studio" matched C:\Program Files\Microsoft Visual Studio
// (containing only VS2022's "2022" folder) as a Certain residual.
func TestWindowsResidualFamilyDirectoryFollowsGenerationEvidence(t *testing.T) {
	root := t.TempDir()
	programFiles := filepath.Join(root, "Program Files")
	family := filepath.Join(programFiles, "Microsoft Visual Studio")
	if err := os.MkdirAll(filepath.Join(family, "2022"), 0700); err != nil {
		t.Fatal(err)
	}
	x86 := filepath.Join(root, "Program Files (x86)")
	shared := filepath.Join(x86, "Microsoft Visual Studio")
	for _, child := range []string{"2022", "Installer", "Shared"} {
		if err := os.MkdirAll(filepath.Join(shared, child), 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(root, "ProgramData")
	owned := filepath.Join(data, "Microsoft Visual Studio", "11.0")
	if err := os.MkdirAll(owned, 0700); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(programFiles, "Notion")
	if err := os.MkdirAll(filepath.Join(control, "Cache"), 0700); err != nil {
		t.Fatal(err)
	}
	roots := windowsResidualRoots{data: []string{programFiles, x86, data}, system: filepath.Join(root, "Windows")}
	version := "11.0.50727"
	app := InstalledApp{ID: "suite:vs", Name: "Microsoft Visual Studio 2012", Version: version, Publisher: "Microsoft Corporation"}
	result, err := scanWindowsAppResiduals(context.Background(), app, newWindowsResidualFixture(), roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		norm := cleaner.Norm(item.Kind.Path)
		if norm == cleaner.Norm(family) || norm == cleaner.Norm(shared) {
			t.Errorf("family container claimed as residual: %s (%d)", item.Kind.Path, item.Confidence)
		}
	}
	if !slices.ContainsFunc(result.Items, func(i ResidualItem) bool {
		return cleaner.Norm(i.Kind.Path) == cleaner.Norm(owned) && i.Confidence == Certain
	}) {
		t.Fatal("own-generation child 11.0 missing as a certain residual")
	}

	notion := InstalledApp{ID: "notion", Name: "Notion 3.0.1", Publisher: "Notion Labs"}
	controlResult, err := scanWindowsAppResiduals(context.Background(), notion, newWindowsResidualFixture(), roots)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(controlResult.Items, func(i ResidualItem) bool {
		return cleaner.Norm(i.Kind.Path) == cleaner.Norm(control)
	}) {
		t.Fatal("generation-free single-instance directory no longer claimed")
	}
}

// When suite family products are still registered with Windows Installer, the
// install tree is NOT safe residue: deleting it would orphan live products and
// manufacture the broken installations the suite recovery exists to remove.
// The tree must drop to Possible so it is never default-selected.
func TestSuiteInstallTreeDemotedWhileFamilyProductsRegistered(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "Microsoft Visual Studio 11.0")
	if err := os.MkdirAll(install, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "devenv.exe"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	suite := SuiteInstallation{ID: "microsoft-visual-studio-2012"}
	app := InstalledApp{ID: "suite:microsoft-visual-studio-2012", Name: "Microsoft Visual Studio 2012", Publisher: "Microsoft Corporation", InstallLocation: &install, Suite: &suite}
	reader := newWindowsResidualFixture()
	roots := windowsResidualRoots{system: filepath.Join(root, "Windows")}

	claim := func(items []ResidualItem) Confidence {
		for _, item := range items {
			if item.Source == ResidualInstallDir && cleaner.Norm(item.Kind.Path) == cleaner.Norm(install) {
				return item.Confidence
			}
		}
		return Possible
	}
	c := newWindowsResidualContext(app, snapshot)
	if got := claim(scanWindowsResidualFiles(context.Background(), app, c, reader, roots)); got != Certain {
		t.Fatalf("no family products registered: tree confidence=%v, want Certain", got)
	}
	c.suiteFamilyInstalled = true
	if got := claim(scanWindowsResidualFiles(context.Background(), app, c, reader, roots)); got != Possible {
		t.Fatalf("family products still registered: tree confidence=%v, want Possible (never default-selected)", got)
	}
}
