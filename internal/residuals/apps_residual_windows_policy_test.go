package residuals

import (
	"context"
	"encoding/binary"
	"errors"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

type windowsResidualFixture struct {
	subs          map[string][]string
	values        map[string]map[string]string
	keys          map[string]bool
	shortcuts     map[string]string
	subkeysDenied string
}

func newWindowsResidualFixture() *windowsResidualFixture {
	return &windowsResidualFixture{map[string][]string{}, map[string]map[string]string{}, map[string]bool{}, map[string]string{}, ""}
}
func (f *windowsResidualFixture) KeyExists(root, path string) bool { return f.keys[root+":"+path] }
func (f *windowsResidualFixture) Subkeys(root, path string) []string {
	names, _ := f.SubkeysChecked(root, path)
	return names
}
func (f *windowsResidualFixture) SubkeysChecked(root, path string) ([]string, error) {
	key := root + ":" + path
	if key == f.subkeysDenied {
		return nil, os.ErrPermission
	}
	return f.subs[key], nil
}
func (f *windowsResidualFixture) Values(root, path string) map[string]string {
	return f.values[root+":"+path]
}
func (f *windowsResidualFixture) Value(root, path, name string) string {
	return f.values[root+":"+path][name]
}
func (f *windowsResidualFixture) Expand(text string) string {
	return asciiLower(strings.ReplaceAll(strings.Trim(text, `"`), "/", `\`))
}
func (f *windowsResidualFixture) ShortcutTargets(path, executable string) bool {
	return f.shortcuts[path] == executable && executable != ""
}
func residualFixtureWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func windowsResidualTestContext(t *testing.T, name string) windowsResidualContext {
	t.Helper()
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	return newWindowsResidualContext(InstalledApp{Name: name}, snapshot)
}
func TestWindowsResidualNamePolicy(t *testing.T) {
	c := windowsResidualTestContext(t, "Remote Desktop Manager")
	for _, name := range []string{"Desktop", "Programs", "Public", "Remote", "Manager"} {
		if c.matches(name) {
			t.Errorf("claimed generic/short name %q", name)
		}
	}
	if !c.matches("Remote Desktop Manager 2024") {
		t.Fatal("complete name not matched")
	}
	if windowsResidualName("同花顺 v9.50") != "同花顺v950" {
		t.Fatal("CJK normalization")
	}
	for _, name := range []string{"App", "Microsoft", "青简"} {
		if windowsResidualTestContext(t, name).matchable() {
			t.Errorf("unsafe fuzzy token %q", name)
		}
	}
	if c.mentions(`C:\anything`) {
		t.Fatal("empty installation matches text")
	}
	c.install = `c:\program files\foo`
	if !c.mentions(`"C:/Program Files/Foo/app.exe" --run`) {
		t.Fatal("missing path text evidence")
	}
	for _, sibling := range []string{`C:\Program Files\Foo2\app.exe`, `C:\Program Files\Foo_old\app.exe`, `C:\Program Files\Foo.bak\app.exe`, `my_c:\Program Files\Foo\app.exe`, `C:\Program Files\Foo Insiders\app.exe`, `C:\Program Files\Foo (old)\app.exe`} {
		if c.mentions(sibling) {
			t.Errorf("mentions matched non-boundary path %q", sibling)
		}
	}
	if !c.mentions(`C:\Program Files\Foo2\other.exe; "C:\Program Files\Foo\app.exe"`) {
		t.Fatal("mentions missed later bounded match after sibling prefix")
	}
}

func TestWindowsResidualVendorRegKeyRejectsSharedAndForeignKeys(t *testing.T) {
	install := `D:\Program Files\Tencent\Androws\Application`
	app := InstalledApp{
		Name:            "腾讯移动应用引擎",
		Publisher:       "Tencent",
		InstallLocation: &install,
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	c := newWindowsResidualContext(app, snapshot)
	f := newWindowsResidualFixture()
	put := func(root, path string, values map[string]string) { f.values[root+":"+path] = values }

	f.subs[`HKCU:Software`] = []string{"AMD", "Microsoft", "SomeThirdPartyTool", "Tencent"}
	f.subs[`HKCU:Software\AMD`] = []string{"HKIDs", "SingleHit"}
	put("HKCU", `Software\AMD\HKIDs`, map[string]string{
		"38F8*cefrendererprocess.exe": `ExePath?D:\Program Files\Tencent\Androws\Application\5.10.7500.6534\CefRendererProcess.exe*sta_lo?4025552772*api?DX11`,
		"37DC*shellhost.exe":          `ExePath?C:\Windows\System32\ShellHost.exe*sta_lo?3961085452*api?DX11`,
		"7FD8*notion.exe":             `ExePath?C:\Users\alice\AppData\Local\Programs\Notion\Notion.exe*sta_lo?257534492*api?DX11`,
	})
	put("HKCU", `Software\AMD\SingleHit`, map[string]string{
		"38F8*cefrendererprocess.exe": `ExePath?D:\Program Files\Tencent\Androws\Application\CefRendererProcess.exe*api?DX11`,
	})
	f.subs[`HKCU:Software\Microsoft`] = []string{"SomeHistory"}
	put("HKCU", `Software\Microsoft\SomeHistory`, map[string]string{
		"Last": `D:\Program Files\Tencent\Androws\Application\Androws.exe`,
	})
	f.subs[`HKCU:Software\SomeThirdPartyTool`] = []string{"GameTracker"}
	put("HKCU", `Software\SomeThirdPartyTool\GameTracker`, map[string]string{
		"a": `D:\Program Files\Tencent\Androws\Application\Androws.exe`,
		"b": `C:\Program Files\OtherGame\game.exe`,
	})
	// Multi-product vendor parent: Tencent itself mentions Androws, while a sibling
	// subkey belongs to Weixin. Only the dedicated Androws child may be claimed.
	put("HKCU", `Software\Tencent`, map[string]string{
		"LastInstall": `D:\Program Files\Tencent\Androws\Application`,
	})
	f.subs[`HKCU:Software\Tencent`] = []string{"Androws", "Weixin"}
	put("HKCU", `Software\Tencent\Androws`, map[string]string{
		"InstallDir": `D:\Program Files\Tencent\Androws\Application`,
		"DataDir":    `C:\Users\alice\AppData\Roaming\Androws`,
	})
	put("HKCU", `Software\Tencent\Weixin`, map[string]string{
		"InstallDir": `C:\Program Files\Tencent\Weixin`,
	})

	items := scanWindowsResidualRegistry(context.Background(), app, c, f)
	var vendorPaths []string
	for _, item := range items {
		if item.Source == ResidualVendorRegKey {
			vendorPaths = append(vendorPaths, item.Kind.Root.Label()+`\`+item.Kind.Path)
		}
	}
	want := []string{`HKCU\Software\Tencent\Androws`}
	if !slices.Equal(vendorPaths, want) {
		t.Fatalf("vendor registry keys = %v, want %v", vendorPaths, want)
	}

	// Even when uninstalling an AMD product itself, a shared table like HKIDs
	// with foreign process paths is still rejected, while its own dedicated key
	// remains claimable.
	amdInstall := `C:\Program Files\AMD\RadeonTool`
	amdApp := InstalledApp{Name: "AMD Radeon Tool", Publisher: "AMD", InstallLocation: &amdInstall}
	amdCtx := newWindowsResidualContext(amdApp, snapshot)
	f.subs[`HKCU:Software\AMD`] = []string{"HKIDs", "RadeonTool"}
	put("HKCU", `Software\AMD\HKIDs`, map[string]string{
		"1": `ExePath?C:\Program Files\AMD\RadeonTool\tool.exe*api?DX11`,
		"2": `ExePath?C:\Windows\System32\ShellHost.exe*api?DX11`,
	})
	put("HKCU", `Software\AMD\RadeonTool`, map[string]string{
		"InstallDir": `C:\Program Files\AMD\RadeonTool`,
	})
	amdItems := scanWindowsResidualRegistry(context.Background(), amdApp, amdCtx, f)
	var amdVendorPaths []string
	for _, item := range amdItems {
		if item.Source == ResidualVendorRegKey {
			amdVendorPaths = append(amdVendorPaths, item.Kind.Root.Label()+`\`+item.Kind.Path)
		}
	}
	if !slices.Equal(amdVendorPaths, []string{`HKCU\Software\AMD\RadeonTool`}) {
		t.Fatalf("amd vendor registry keys = %v, want [HKCU\\Software\\AMD\\RadeonTool]", amdVendorPaths)
	}

	// Real Tencent installers publish "Tencent Technology(Shenzhen) Company
	// Limited", siblings often record no paths, and the foreign program can sit a
	// level deeper. A first-level key with subkeys is never claimed wholesale.
	realApp := app
	realApp.Publisher = "Tencent Technology(Shenzhen) Company Limited"
	realCtx := newWindowsResidualContext(realApp, snapshot)
	g := newWindowsResidualFixture()
	g.subs[`HKCU:Software`] = []string{"Tencent"}
	g.values[`HKCU:Software\Tencent`] = map[string]string{"LastInstall": install}
	g.subs[`HKCU:Software\Tencent`] = []string{"Androws", "QQ", "Locked"}
	g.values[`HKCU:Software\Tencent\Androws`] = map[string]string{"InstallDir": install}
	g.values[`HKCU:Software\Tencent\QQ`] = map[string]string{"Theme": "dark"}
	g.subs[`HKCU:Software\Tencent\QQ`] = []string{"Deep"}
	g.values[`HKCU:Software\Tencent\QQ\Deep`] = map[string]string{"Exe": `C:\Program Files\Tencent\QQ\QQ.exe`}
	var realVendorPaths []string
	for _, item := range scanWindowsResidualRegistry(context.Background(), realApp, realCtx, g) {
		if item.Source == ResidualVendorRegKey {
			realVendorPaths = append(realVendorPaths, item.Kind.Root.Label()+`\`+item.Kind.Path)
		}
	}
	if !slices.Equal(realVendorPaths, want) {
		t.Fatalf("real-publisher vendor registry keys = %v, want %v", realVendorPaths, want)
	}
	g.subkeysDenied = `HKCU:Software\Tencent`
	for _, item := range scanWindowsResidualRegistry(context.Background(), realApp, realCtx, g) {
		if item.Source == ResidualVendorRegKey {
			t.Fatalf("claimed vendor key after subkey enumeration failed: %s", item.Kind.Path)
		}
	}
}

func TestWindowsResidualSingleWordNameNeedsTokenBoundary(t *testing.T) {
	c := windowsResidualTestContext(t, "Factory")
	if c.matches("FormatFactory") {
		t.Fatal("single-word app claimed a concatenated unrelated product name")
	}
	for _, name := range []string{"Factory", "Factory Beta", "The San Francisco AI Factory, Inc"} {
		if !c.matches(name) {
			t.Errorf("separated factory word not matched: %q", name)
		}
	}
}

func TestWindowsResidualExeEvidenceRequiresExactNonGenericBasename(t *testing.T) {
	for _, row := range []struct {
		text, exe string
		want      bool
	}{
		{`C:\Apps\Factory\fixture.exe --run`, "fixture.exe", true},
		{`"C:\Apps\Factory\fixture.exe"`, "fixture.exe", true},
		{`D:\other\myfixture.exe`, "fixture.exe", false},
		{`D:\other\fixture.exe.config`, "fixture.exe", false},
		{`C:\Program Files (x86)\Microsoft\EdgeUpdate\MicrosoftEdgeUpdate.exe`, "update.exe", false},
		{`C:\Program Files\CCleaner\CCUpdate.exe`, "update.exe", false},
		{`C:\Users\me\Programs\Opera\autoupdate\opera_autoupdate.exe`, "update.exe", false},
	} {
		if got := windowsResidualExeMentioned(row.text, row.exe); got != row.want {
			t.Errorf("windowsResidualExeMentioned(%q, %q)=%v want %v", row.text, row.exe, got, row.want)
		}
	}
}

func TestWindowsResidualFactoryDoesNotClaimFormatFactoryOrUpdaterTasks(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "Factory")
	residualFixtureWrite(t, filepath.Join(install, "Update.exe"), "uninstaller")
	programFiles := filepath.Join(root, "Program Files (x86)")
	residualFixtureWrite(t, filepath.Join(programFiles, "FormatFactory", "formatfactory.exe"), "unrelated")
	startMenu := filepath.Join(root, "Start Menu")
	residualFixtureWrite(t, filepath.Join(startMenu, "The San Francisco AI Factory, Inc", "Factory.lnk"), "shortcut")
	tasks := filepath.Join(root, "Windows", "System32", "Tasks")
	for name, command := range map[string]string{
		"MicrosoftEdgeUpdateTaskMachineCore":    `C:\Program Files (x86)\Microsoft\EdgeUpdate\MicrosoftEdgeUpdate.exe`,
		"CCleaner Update":                       `C:\Program Files\CCleaner\CCUpdate.exe`,
		"Opera scheduled Autoupdate 1786713817": `C:\Users\me\Programs\Opera\autoupdate\opera_autoupdate.exe`,
		"Rogue Update":                          `D:\other\update.exe`,
		"Factory Update":                        filepath.Join(install, "Update.exe"),
	} {
		residualFixtureWrite(t, filepath.Join(tasks, name), "<Command>"+command+"</Command>")
	}
	roots := windowsResidualRoots{data: []string{programFiles}, shortcuts: []string{startMenu}, system: filepath.Join(root, "Windows")}
	uninstall := install + `\Update.exe --uninstall`
	app := InstalledApp{ID: "factory", Name: "Factory", Publisher: "Factory AI", InstallLocation: &install, UninstallString: &uninstall}
	result, err := scanWindowsAppResiduals(context.Background(), app, newWindowsResidualFixture(), roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		base := asciiLower(filepath.Base(item.Kind.Path))
		if base == "formatfactory" || strings.Contains(base, "edgeupdate") || strings.Contains(base, "ccleaner") || strings.Contains(base, "opera") || strings.Contains(base, "rogue update") {
			t.Errorf("unrelated residual claimed: %+v", item)
		}
	}
	if !slices.ContainsFunc(result.Items, func(i ResidualItem) bool {
		return i.Kind.Type == ResidualScheduledTask && strings.Contains(asciiLower(i.Kind.Path), "factory update") && i.Confidence == Certain
	}) {
		t.Fatal("factory task backed by install path missing")
	}
	if !slices.ContainsFunc(result.Items, func(i ResidualItem) bool {
		return i.Source == ResidualStartMenuDir && strings.Contains(asciiLower(i.Kind.Path), "the san francisco ai factory")
	}) {
		t.Fatal("factory start-menu folder missing")
	}
}

func TestWindowsResidualRegistryRoutesAndViews(t *testing.T) {
	c := windowsResidualTestContext(t, "FixtureApp")
	c.install = `c:\apps\fixture`
	c.exes = []string{"fixture.exe"}
	f := newWindowsResidualFixture()
	put := func(root, path string, values map[string]string) { f.values[root+":"+path] = values }
	app := InstalledApp{Name: "FixtureApp", RegistryRoot: AppHKLM32, RegistrySubpath: `SOFTWARE\ARP\fixture`}
	f.keys["HKLM32:"+app.RegistrySubpath] = true
	for _, root := range []AppRegRoot{AppHKCU, AppHKLM, AppHKLM32} {
		base := "SOFTWARE"
		if root == AppHKCU {
			base = "Software"
		}
		if root == AppHKLM32 {
			base += `\WOW6432Node`
		}
		f.keys[root.Label()+":"+base+`\FixtureApp`] = true
		f.subs[root.Label()+":"+base] = []string{"Vendor", "FixtureApp Extra", "WOW6432Node"}
		put(root.Label(), base+`\Vendor`, map[string]string{"install": `c:\apps\fixture\bin`})
		put(root.Label(), c.anchor("run_keys"), map[string]string{"path": `c:\apps\fixture\bin\a.exe`, "exe": `x:\other\fixture.exe --start`, "FixtureApp weak": "unrelated", "other": "unrelated"})
		if root != AppHKCU {
			anchor := c.anchor("app_paths_keys")
			f.subs[root.Label()+":"+anchor] = []string{"fixture.exe"}
		}
	}
	put("HKCU", c.anchor("user_environment_keys"), map[string]string{"EXACT_HOME": `c:\apps\fixture`, "EXACT_EXE": "fixture.exe", "FixtureApp_HOME": "unrelated", "UNRELATED": "none"})
	put("HKLM", c.anchor("user_environment_keys"), map[string]string{"EXACT_HOME": `c:\apps\fixture`})
	services := c.anchor("service_keys")
	f.subs["HKLM:"+services] = []string{"precise", "FixtureApp weak", "FixtureApp empty"}
	put("HKLM", services+`\precise`, map[string]string{"ImagePath": `c:\apps\fixture\svc.exe`})
	put("HKLM", services+`\FixtureApp weak`, map[string]string{"ImagePath": `c:\other\svc.exe`})
	put("HKLM", c.anchor("firewall_keys"), map[string]string{"owned": `App=c:\apps\fixture\app.exe`, "unrelated": "other"})
	f.subs["HKLM:"+c.anchor("tracing_keys")] = []string{"FixtureApp_RASAPI32"}
	f.subs["HKLM:"+c.anchor("heap_leak_keys")] = []string{"FIXTURE.EXE"}
	for _, anchor := range c.list("app_compat_keys") {
		for _, root := range []string{"HKCU", "HKLM"} {
			put(root, anchor, map[string]string{`c:\apps\fixture\a.exe`: "compat"})
		}
	}
	put("HKLM", c.anchor("installer_folder_keys"), map[string]string{`c:\apps\fixture\`: ""})
	put("HKCU", c.anchor("mui_cache_keys"), map[string]string{`c:\apps\fixture\a.exe`: "title"})
	put("HKLM", c.anchor("registered_apps_keys"), map[string]string{"FixtureApp": `SOFTWARE\FixtureApp\Capabilities`})
	items := scanWindowsResidualRegistry(context.Background(), app, c, f)
	want := map[ResidualSource]Confidence{ResidualUninstallEntry: Certain, ResidualConfigRegKey: Certain, ResidualLikelyConfigRegKey: Possible, ResidualVendorRegKey: Certain, ResidualAppPathsEntry: Certain, ResidualStartupEntry: Certain, ResidualUserEnvEntry: Certain, ResidualService: Certain, ResidualLikelyService: Possible, ResidualFirewallRule: Certain, ResidualRasTrace: Possible, ResidualLeakDiagnostics: Certain, ResidualCompatSetting: Certain, ResidualInstallerFolderEntry: Certain, ResidualProgramNameCache: Certain, ResidualDefaultProgramsEntry: Possible}
	for source, confidence := range want {
		if !slices.ContainsFunc(items, func(i ResidualItem) bool { return i.Source == source && i.Confidence == confidence }) {
			t.Errorf("missing %s %v", source, confidence)
		}
	}
	for _, root := range []AppRegRoot{AppHKCU, AppHKLM, AppHKLM32} {
		if !slices.ContainsFunc(items, func(i ResidualItem) bool {
			return i.Source == ResidualStartupEntry && i.Kind.Root == root && i.Kind.Name == "path"
		}) {
			t.Errorf("missing Run view %v", root)
		}
	}
	for _, item := range items {
		if item.Source == ResidualUserEnvEntry && (item.Kind.Root != AppHKCU || item.Kind.Type != ResidualRegistryValue || item.Kind.Name == "UNRELATED") {
			t.Errorf("invalid environment claim %+v", item)
		}
		if strings.HasSuffix(item.Kind.Path, "FixtureApp empty") {
			t.Fatal("empty ImagePath service claimed")
		}
		if item.Kind.Name == "FixtureApp weak" && item.Confidence != Possible {
			t.Fatal("name-only Run granted authority")
		}
	}
	changed := &rules.RuleSnapshot{Bundle: core.ClonePlanValue(c.snapshot.Bundle)}
	changed.Definition("residual-windows").Lists["user_environment_keys"] = nil
	c.snapshot = changed
	if slices.ContainsFunc(scanWindowsResidualRegistry(context.Background(), app, c, f), func(i ResidualItem) bool { return i.Source == ResidualUserEnvEntry }) {
		t.Fatal("empty anchor did not disable scan")
	}
}

func TestWindowsResidualCOMOwnershipAndShellLinks(t *testing.T) {
	c := windowsResidualTestContext(t, "FixtureApp")
	c.install = `c:\apps\fixture`
	f := newWindowsResidualFixture()
	guid, other := "{12345678-1234-1234-1234-1234567890AB}", "{87654321-1234-1234-1234-1234567890AB}"
	for _, base := range c.list("com_classes_roots") {
		for _, root := range []string{"HKLM", "HKCU"} {
			if root == "HKCU" {
				base = strings.Replace(base, "SOFTWARE", "Software", 1)
			}
			f.subs[root+":"+base+`\CLSID`] = []string{guid, other, "{00000000-0000-0000-0000-000000000000}"}
			f.values[root+":"+base+`\CLSID\`+guid+`\InprocServer32`] = map[string]string{"": `c:\apps\fixture\component.dll`}
			f.values[root+":"+base+`\CLSID\`+other+`\InprocServer32`] = map[string]string{"": `c:\windows\system32\other.dll`}
			f.values[root+":"+base+`\CLSID\`+guid+`\ProgID`] = map[string]string{"": "Fixture.Object"}
			f.keys[root+":"+base+`\Fixture.Object`] = true
			f.subs[root+":"+base+`\TypeLib`] = []string{guid}
			f.subs[root+":"+base+`\TypeLib\`+guid] = []string{"1.0"}
			f.values[root+":"+base+`\TypeLib\`+guid+`\1.0\0\win64`] = map[string]string{"": `c:\apps\fixture\library.tlb`}
		}
	}
	for _, root := range []string{"HKLM", "HKLM32", "HKCU"} {
		parent := c.anchor("shell_extension_parents")
		approved := c.anchor("shell_extension_approved_keys")
		if root == "HKCU" {
			parent = strings.Replace(parent, "SOFTWARE", "Software", 1)
			approved = strings.Replace(approved, "SOFTWARE", "Software", 1)
		}
		f.subs[root+":"+parent] = []string{"handler", other}
		f.values[root+":"+parent+`\handler`] = map[string]string{"": " " + strings.ToLower(guid) + " "}
		f.values[root+":"+approved] = map[string]string{guid: "name", other: "name"}
	}
	items := scanWindowsResidualCOM(context.Background(), c, f)
	for _, item := range items {
		if strings.Contains(item.Kind.Path, other) || item.Kind.Name == other {
			t.Fatal("unowned GUID claimed")
		}
	}
	for _, root := range []AppRegRoot{AppHKLM, AppHKLM32, AppHKCU} {
		if !slices.ContainsFunc(items, func(i ResidualItem) bool {
			return i.Source == ResidualShellExtension && i.Kind.Root == root && i.Kind.Type == ResidualRegistryValue
		}) {
			t.Errorf("missing approved view %v", root)
		}
	}
	if !slices.ContainsFunc(items, func(i ResidualItem) bool { return strings.HasSuffix(i.Kind.Path, "Fixture.Object") }) || !slices.ContainsFunc(items, func(i ResidualItem) bool { return strings.Contains(i.Kind.Path, "TypeLib") }) {
		t.Fatal("missing ProgID/TypeLib")
	}
	for _, item := range items {
		if strings.Contains(item.Kind.Path, `\\`) {
			t.Fatalf("emitted registry path contains double backslash that cleaner rejects: %q", item.Kind.Path)
		}
	}
}

func TestWindowsResidualRegistryAnchorsHaveCleanPathSegments(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		"run_keys", "app_paths_keys", "service_keys", "firewall_keys",
		"tracing_keys", "heap_leak_keys", "installer_folder_keys", "registered_apps_keys",
		"user_environment_keys", "mui_cache_keys", "app_compat_keys",
		"shell_extension_parents", "shell_extension_approved_keys", "com_classes_roots",
	}
	for _, key := range keys {
		values := snapshot.List("residual-windows", key)
		if len(values) == 0 {
			t.Fatalf("missing residual-windows anchor list %q", key)
		}
		for _, path := range values {
			if path == "" || strings.ContainsAny(path, "/\x00\r\n") || strings.HasPrefix(path, `\`) || strings.HasSuffix(path, `\`) {
				t.Fatalf("invalid registry anchor in %s: %q", key, path)
			}
			for _, part := range strings.Split(path, `\`) {
				if part == "" || part == "." || part == ".." {
					t.Fatalf("empty or dot registry path segment in %s: %q", key, path)
				}
			}
		}
	}
}

func TestWindowsResidualScanAndPostUninstallVerification(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "installed")
	exe := filepath.Join(install, "fixture.exe")
	residualFixtureWrite(t, exe, "program")
	roots := windowsResidualRoots{data: []string{filepath.Join(root, "data")}, shortcuts: []string{filepath.Join(root, "Desktop")}, local: filepath.Join(root, "local"), system: filepath.Join(root, "Windows")}
	for _, path := range []string{filepath.Join(roots.data[0], "FixtureApp", "config"), filepath.Join(roots.data[0], "FixtureApp Extra", "log"), filepath.Join(roots.shortcuts[0], "Vendor", "FixtureApp.lnk"), filepath.Join(roots.system, "Prefetch", "FIXTURE.EXE-AB12CD34.pf"), filepath.Join(roots.local, "CrashDumps", "fixture.exe.123.dmp")} {
		residualFixtureWrite(t, path, "content")
	}
	residualFixtureWrite(t, filepath.Join(roots.system, "Prefetch", "FIXTURE.EXE-NOTAHASH.pf"), "not prefetch")
	tasks := filepath.Join(roots.system, "System32", "Tasks")
	residualFixtureWrite(t, filepath.Join(tasks, "Vendor", "exact"), "<Command>"+exe+"</Command>")
	residualFixtureWrite(t, filepath.Join(tasks, "weak"), `<Command>D:\other\fixture.exe</Command>`)
	residualFixtureWrite(t, filepath.Join(tasks, "system-exe"), `<Command>C:\Windows\System32\fixture.exe</Command>`)
	residualFixtureWrite(t, filepath.Join(tasks, "Microsoft", "Windows", "excluded"), exe)
	residualFixtureWrite(t, filepath.Join(roots.shortcuts[0], "a", "b", "c", "d", "FixtureApp.lnk"), "too deep")
	f := newWindowsResidualFixture()
	app := InstalledApp{ID: "fixture", Name: "FixtureApp", InstallLocation: &install}
	result, err := scanWindowsAppResiduals(context.Background(), app, f, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []ResidualSource{ResidualInstallDir, ResidualAppDataDir, ResidualLikelyAppDataDir, ResidualShortcut, ResidualTaskSource, ResidualPrefetchFile, ResidualCrashDump} {
		if !slices.ContainsFunc(result.Items, func(i ResidualItem) bool { return i.Source == source }) {
			t.Errorf("missing %s", source)
		}
	}
	for _, item := range result.Items {
		snapshot, err := rules.CurrentRules()
		if err != nil {
			t.Fatal(err)
		}
		if item.Rule == nil || item.Rule.ID() != "residual-windows" || item.Rule.Observation().RuleVersion != snapshot.Definition("residual-windows").Version || item.Rule.Observation().Schema == 0 {
			t.Fatal("missing complete rule observation")
		}
		if item.Kind.Path == roots.shortcuts[0] || strings.Contains(item.Kind.Path, "excluded") || strings.Contains(item.Kind.Path, "system-exe") || strings.Contains(item.Kind.Path, "NOTAHASH") || strings.Contains(cleaner.Norm(item.Kind.Path), `\d\fixtureapp`) {
			t.Fatalf("escaped bounds: %+v", item)
		}
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	residualFixtureWrite(t, filepath.Join(install, "leftover"), "x")
	residualFixtureWrite(t, filepath.Join(install, "late-extra"), "late")
	remaining, err := verifyWindowsAppResiduals(context.Background(), result.Items, f, roots.system)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range remaining {
		if item.Source == ResidualInstallDir {
			if item.Kind.Bytes != 5 || item.Identity != result.Items[0].Identity {
				t.Fatal("verification refreshed identity or missed new directory size")
			}
		}
	}
	if len(remaining) != len(result.Items) {
		t.Fatal("existing candidates incorrectly dropped")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scanWindowsAppResiduals(cancelled, app, f, roots); !errors.Is(err, context.Canceled) {
		t.Fatal("scan cancellation")
	}
	if _, err := verifyWindowsAppResiduals(cancelled, result.Items, f, roots.system); !errors.Is(err, context.Canceled) {
		t.Fatal("verify cancellation")
	}
}

func TestWindowsResidualAliasRequiresCompleteRegistration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "Qingjian")
	residualFixtureWrite(t, filepath.Join(path, "learning.log"), "data")
	const id = "{A7E3C1F2-5B94-4D6A-9C0E-2F8B1D3A6E70}_is1"
	app := InstalledApp{ID: id, Name: "青简", Publisher: "青简", Version: "0.1.0", RegistryRoot: AppHKLM, RegistrySubpath: `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\` + id}
	f := newWindowsResidualFixture()
	roots := windowsResidualRoots{data: []string{root}, system: filepath.Join(root, "Windows")}
	for _, name := range []string{"青简", "青简 0.1.0", "青简 version 0.1.0", "青简 版本 0.1.0"} {
		a := app
		a.Name = name
		result, err := scanWindowsAppResiduals(context.Background(), a, f, roots)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != 1 || result.Items[0].Kind.Path != path || result.Items[0].Confidence != Possible || len(result.DefaultSelection()) != 0 {
			t.Fatalf("alias not manually selected: %+v", result)
		}
	}
	for n := range 6 {
		a := app
		switch n {
		case 0:
			a.ID = "wrong"
		case 1:
			a.Publisher = "wrong"
		case 2:
			a.Name = "青简工具"
		case 3:
			a.RegistrySubpath = "wrong"
		case 4:
			a.IsSystemComponent = true
		case 5:
			a.RegistryRoot = AppUnregistered
		}
		result, err := scanWindowsAppResiduals(context.Background(), a, f, roots)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(result.Items, func(i ResidualItem) bool { return i.Kind.Path == path }) {
			t.Errorf("incomplete registration %d claimed alias", n)
		}
	}
}

func TestWindowsResidualDiscoveryCannotOwnParentOrWeakNames(t *testing.T) {
	root := t.TempDir()
	exe, shortcut := filepath.Join(root, "downloads", "fixture.exe"), filepath.Join(root, "FixtureApp.lnk")
	residualFixtureWrite(t, exe, "program")
	residualFixtureWrite(t, shortcut, "shortcut")
	roots := windowsResidualRoots{data: []string{filepath.Join(root, "data")}, system: filepath.Join(root, "Windows")}
	residualFixtureWrite(t, filepath.Join(roots.data[0], "FixtureApp", "log"), "data")
	f := newWindowsResidualFixture()
	f.shortcuts[shortcut] = exe
	instance, err := core.CaptureInstallation(exe, []string{exe, shortcut})
	if err != nil {
		t.Fatal(err)
	}
	plan := core.NewCleanupPlan(core.EngineRuleRef(), nil)
	plan.SetInstallation(instance)
	app := InstalledApp{Name: "FixtureApp", InstallLocation: &exe, Discovery: &AppDiscovery{Executable: exe, ProgramPaths: []string{exe}, Shortcuts: []string{shortcut}, Plan: plan}}
	result, err := scanWindowsAppResiduals(context.Background(), app, f, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		if item.Kind.Path == filepath.Dir(exe) {
			t.Fatal("portable executable inferred parent ownership")
		}
		if item.Source == ResidualAppDataDir && item.Confidence != Possible {
			t.Fatal("weak data authority")
		}
	}
	if err := os.Rename(exe, exe+".old"); err != nil {
		t.Fatal(err)
	}
	residualFixtureWrite(t, exe, "program")
	if _, err := scanWindowsAppResiduals(context.Background(), app, f, roots); err == nil {
		t.Fatal("replaced frozen artifact recaptured")
	}
}

func TestWindowsResidualTaskEncodingAndVerificationKinds(t *testing.T) {
	text := `<Command>C:\App\fixture.exe</Command>`
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		var data []byte
		if order == binary.LittleEndian {
			data = []byte{255, 254}
		} else {
			data = []byte{254, 255}
		}
		for _, word := range utf16.Encode([]rune(text)) {
			var pair [2]byte
			order.PutUint16(pair[:], word)
			data = append(data, pair[:]...)
		}
		if windowsResidualTaskText(data) != text {
			t.Fatal("task XML encoding")
		}
	}
	f := newWindowsResidualFixture()
	f.keys[`HKLM32:SOFTWARE\fixture`] = true
	f.values[`HKCU:Environment`] = map[string]string{"Path": "text"}
	items := []ResidualItem{CertainResidual(ResidualKind{Type: ResidualRegistryKey, Root: AppHKLM32, Path: `SOFTWARE\fixture`}, ResidualUninstallEntry), CertainResidual(ResidualKind{Type: ResidualRegistryKey, Root: AppHKLM, Path: `SOFTWARE\fixture`}, ResidualUninstallEntry), CertainResidual(ResidualKind{Type: ResidualRegistryValue, Root: AppHKCU, Path: "Environment", Name: "PATH"}, ResidualUserEnvEntry), CertainResidual(ResidualKind{Type: ResidualSystemExtension}, ResidualExtensionSource)}
	out, err := verifyWindowsAppResiduals(context.Background(), items, f, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].Kind.Root != AppHKLM32 || out[1].Kind.Name != "PATH" {
		t.Fatalf("wrong views/kinds: %+v", out)
	}
}

func TestWindowsResidualServiceRejectsSystemServices(t *testing.T) {
	c := windowsResidualTestContext(t, "Acme License Manager")
	c.install = `c:\program files (x86)\acme\licensetools`
	app := InstalledApp{Name: "Acme License Manager"}
	services := c.anchor("service_keys")

	systemCases := []struct {
		label      string
		svcName    string
		imagePath  string
		serviceDLL string
	}{
		{"svchost-unexpanded", "LicenseManager", `%SystemRoot%\System32\svchost.exe -k LocalService -p`, `%SystemRoot%\System32\LicenseManagerSvc.dll`},
		{"svchost-expanded", "LicenseManager", `C:\WINDOWS\System32\svchost.exe -k LocalService -p`, ""},
		{"systemroot-driver", "LicenseManager", `\SystemRoot\System32\drivers\license.sys`, ""},
		{"relative-driver", "LicenseManager", `System32\drivers\license.sys`, ""},
		{"nt-path-driver", "LicenseManager", `\??\C:\Windows\System32\drivers\license.sys`, ""},
		{"dotnet-host", "LicenseManager", `C:\Windows\Microsoft.NET\Framework64\v4.0.30319\SMSvcHost.exe`, ""},
		{"servicing-exe", "LicenseManager", `C:\Windows\servicing\TrustedInstaller.exe`, ""},
		{"bare-svchost", "LicenseManager", `svchost.exe -k LocalService`, ""},
		{"system-service-dll", "LicenseManager", `C:\ThirdParty\host.exe`, `%SystemRoot%\System32\LicenseManagerSvc.dll`},
	}
	for _, tc := range systemCases {
		t.Run(tc.label, func(t *testing.T) {
			f := newWindowsResidualFixture()
			f.subs["HKLM:"+services] = []string{tc.svcName}
			f.values["HKLM:"+services+`\`+tc.svcName] = map[string]string{"ImagePath": tc.imagePath}
			if tc.serviceDLL != "" {
				f.values["HKLM:"+services+`\`+tc.svcName+`\Parameters`] = map[string]string{"ServiceDll": tc.serviceDLL}
			}
			for _, item := range scanWindowsResidualRegistry(context.Background(), app, c, f) {
				if item.Source == ResidualService || item.Source == ResidualLikelyService {
					t.Fatalf("claimed protected Windows system service %s (%s): %+v", tc.svcName, tc.imagePath, item)
				}
			}
		})
	}

	f := newWindowsResidualFixture()
	f.subs["HKLM:"+services] = []string{
		"Acme License Manager",
		"Acme License Helper",
		"Acme License Manager Extra",
	}
	f.values["HKLM:"+services+`\Acme License Manager`] = map[string]string{
		"ImagePath": `"C:\Program Files (x86)\Acme\LicenseTools\bin\lmgrd.exe" -z`,
	}
	f.values["HKLM:"+services+`\Acme License Helper`] = map[string]string{
		"ImagePath": `"C:\Program Files (x86)\Acme\LicenseTools\bin\helper.exe" --sys C:\Windows\System32\cmd.exe`,
	}
	f.values["HKLM:"+services+`\Acme License Manager Extra`] = map[string]string{
		"ImagePath": `C:\OtherVendor\lm.exe`,
	}
	got := map[string]Confidence{}
	for _, item := range scanWindowsResidualRegistry(context.Background(), app, c, f) {
		if item.Source == ResidualService || item.Source == ResidualLikelyService {
			got[item.Kind.Path] = item.Confidence
		}
	}
	want := map[string]Confidence{
		services + `\Acme License Manager`:       Certain,
		services + `\Acme License Helper`:        Certain,
		services + `\Acme License Manager Extra`: Possible,
	}
	if len(got) != len(want) {
		t.Fatalf("claimed third-party service keys = %v, want %v", got, want)
	}
	for path, conf := range want {
		actual, ok := got[path]
		if !ok || actual != conf {
			t.Fatalf("service %s = (%v, %v), want (%v, true) (all=%v)", path, actual, ok, conf, got)
		}
	}

	// Store app services under Program Files\WindowsApps are not Windows system
	// directory services and must remain claimable by exact install-path match.
	storeCtx := windowsResidualTestContext(t, "Example Tools")
	storeCtx.install = `c:\program files\windowsapps\example.tools_1.0.0.0_x64__examplepublisher`
	storeFix := newWindowsResidualFixture()
	storeFix.subs["HKLM:"+services] = []string{"ExampleWorkerService.Example.Tools"}
	storeFix.values["HKLM:"+services+`\ExampleWorkerService.Example.Tools`] = map[string]string{
		"ImagePath": `"C:\Program Files\WindowsApps\Example.Tools_1.0.0.0_x64__examplepublisher\app\worker.exe"`,
	}
	storeItems := scanWindowsResidualRegistry(context.Background(), InstalledApp{Name: "Example Tools"}, storeCtx, storeFix)
	if !slices.ContainsFunc(storeItems, func(i ResidualItem) bool {
		return i.Source == ResidualService && i.Confidence == Certain && i.Kind.Path == services+`\ExampleWorkerService.Example.Tools`
	}) {
		t.Fatalf("WindowsApps service was wrongly filtered: %+v", storeItems)
	}
}

type serviceEnvironmentFixture struct{ *windowsResidualFixture }

func (f serviceEnvironmentFixture) Expand(text string) string {
	return f.windowsResidualFixture.Expand(strings.ReplaceAll(text, "%ProgramFiles%", `C:\Program Files`))
}

func TestWindowsResidualServiceOwnershipUsesExecutablePath(t *testing.T) {
	app := InstalledApp{Name: "ExampleApp"}
	c := windowsResidualTestContext(t, app.Name)
	c.install = `c:\program files\exampleapp`
	anchor := c.anchor("service_keys")
	f := serviceEnvironmentFixture{newWindowsResidualFixture()}
	f.subs["HKLM:"+anchor] = []string{"BackupAgent", "IndexAgent", "OwnedService"}
	for name, image := range map[string]string{
		"BackupAgent":  `C:\OtherVendor\backup.exe --include "%ProgramFiles%\ExampleApp\data"`,
		"IndexAgent":   `C:\OtherVendor\index.exe --include "C:\Program Files\ExampleApp\data"`,
		"OwnedService": `"%ProgramFiles%\ExampleApp\svc.exe" --quiet`,
	} {
		f.values["HKLM:"+anchor+`\`+name] = map[string]string{"ImagePath": image}
	}
	items := scanWindowsResidualRegistry(context.Background(), app, c, f)
	if len(items) != 1 || items[0].Source != ResidualService || items[0].Confidence != Certain || items[0].Kind.Path != anchor+`\OwnedService` {
		t.Fatalf("service ownership should recognize only the installed executable: %+v", items)
	}
}

func TestWindowsResidualProtectsSharedEnvSystemRegAppPathsAndRegisteredApps(t *testing.T) {
	// 1. Shared user environment variables (especially HKCU\Environment\Path)
	// and multi-entry semicolon lists containing foreign paths must never be
	// claimed for whole-value deletion.
	ollamaInstall := `C:\Users\alice\AppData\Local\Programs\Ollama`
	ollamaApp := InstalledApp{Name: "Ollama version 0.40.19", InstallLocation: &ollamaInstall}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	c := newWindowsResidualContext(ollamaApp, snapshot)
	c.exes = []string{"ollama.exe", "customtool.exe"}
	f := newWindowsResidualFixture()
	f.values["HKCU:Environment"] = map[string]string{
		"Path":         `C:\Users\alice\AppData\Local\Programs\Ollama;C:\Users\alice\go\bin`,
		"PATHEXT":      `.COM;.EXE;.BAT`,
		"TEMP":         `C:\Users\alice\AppData\Local\Temp`,
		"SHARED_TOOLS": `C:\OtherTool\bin;C:\Users\alice\AppData\Local\Programs\Ollama`,
		"OLLAMA_HOME":  `C:\Users\alice\AppData\Local\Programs\Ollama`,
		"OLLAMA_MULTI": `C:\Users\alice\AppData\Local\Programs\Ollama;C:\Users\alice\AppData\Local\Programs\Ollama\bin`,
	}
	// App Paths pointing to a foreign directory must never be claimed solely by
	// exe name collision, while an empty-target or install-owned entry remains valid.
	appPaths := c.anchor("app_paths_keys")
	f.subs["HKLM:"+appPaths] = []string{"customtool.exe", "ollama.exe"}
	f.values["HKLM:"+appPaths+`\customtool.exe`] = map[string]string{"": `C:\OtherApp\customtool.exe`}
	f.values["HKLM:"+appPaths+`\ollama.exe`] = map[string]string{"": `C:\Users\alice\AppData\Local\Programs\Ollama\ollama.exe`}
	// Run key pointing to a Windows system binary must never be claimed by name.
	runKey := c.anchor("run_keys")
	f.values["HKLM:"+runKey] = map[string]string{
		"Ollama": `%SystemRoot%\System32\SecurityHealthSystray.exe`,
	}

	items := scanWindowsResidualRegistry(context.Background(), ollamaApp, c, f)
	var envNames, appPathKeys []string
	for _, item := range items {
		switch item.Source {
		case ResidualUserEnvEntry:
			envNames = append(envNames, item.Kind.Name)
		case ResidualAppPathsEntry:
			appPathKeys = append(appPathKeys, item.Kind.Path[strings.LastIndexByte(item.Kind.Path, '\\')+1:])
		case ResidualStartupEntry:
			t.Fatalf("claimed Windows system Run entry: %+v", item)
		}
	}
	slices.Sort(envNames)
	if !slices.Equal(envNames, []string{"OLLAMA_HOME", "OLLAMA_MULTI"}) {
		t.Fatalf("claimed user env vars = %v, want [OLLAMA_HOME OLLAMA_MULTI]", envNames)
	}
	if !slices.Equal(appPathKeys, []string{"ollama.exe"}) {
		t.Fatalf("claimed App Paths = %v, want [ollama.exe]", appPathKeys)
	}

	// 2. Direct and fuzzy SOFTWARE config key scans must never claim Windows
	// system namespaces (Classes, Policies, Clients, ODBC, OpenSSH, Microsoft)
	// or shared hardware/platform roots for unrelated apps.
	for _, appName := range []string{"Policies", "OpenSSH Policies", "Classes Manager"} {
		ctx := windowsResidualTestContext(t, appName)
		reg := newWindowsResidualFixture()
		for _, root := range []string{"HKCU:Software", "HKLM:SOFTWARE", "HKLM32:SOFTWARE\\WOW6432Node"} {
			reg.keys[root+`\Policies`] = true
			reg.keys[root+`\Classes`] = true
			reg.keys[root+`\OpenSSH`] = true
			reg.subs[root] = []string{"Classes", "Policies", "Clients", "ODBC", "OpenSSH", "Microsoft", "Windows", "Google"}
		}
		for _, item := range scanWindowsResidualRegistry(context.Background(), InstalledApp{Name: appName}, ctx, reg) {
			if item.Source == ResidualConfigRegKey || item.Source == ResidualLikelyConfigRegKey {
				t.Fatalf("app %q claimed system/shared SOFTWARE key: %+v", appName, item)
			}
		}
	}

	// 3. RegisteredApplications must not claim Microsoft/Windows built-in entries
	// when uninstalling an unrelated app whose name fuzzy-matches.
	wmpCtx := windowsResidualTestContext(t, "Windows Media Player Legacy")
	wmpFix := newWindowsResidualFixture()
	regApps := wmpCtx.anchor("registered_apps_keys")
	wmpFix.values["HKLM:"+regApps] = map[string]string{
		"Windows Media Player": `SOFTWARE\Microsoft\MediaPlayer\Capabilities`,
		"Custom Media Player":  `SOFTWARE\CustomVendor\MediaPlayer\Capabilities`,
	}
	for _, item := range scanWindowsResidualRegistry(context.Background(), InstalledApp{Name: "Windows Media Player Legacy", Publisher: "CustomVendor"}, wmpCtx, wmpFix) {
		if item.Source == ResidualDefaultProgramsEntry && item.Kind.Name == "Windows Media Player" {
			t.Fatalf("claimed built-in Microsoft RegisteredApplications entry: %+v", item)
		}
	}

	// 4. Generic bundled runtime executables (python.exe, node.exe, etc.) must
	// not enter c.exes as standalone ownership evidence.
	dir := t.TempDir()
	for _, name := range []string{"python.exe", "node.exe", "msedge.exe", "powershell.exe", "custom_unique_app.exe"} {
		residualFixtureWrite(t, filepath.Join(dir, name), "exe")
	}
	bundledCtx := newWindowsResidualContext(InstalledApp{Name: "BundledApp", InstallLocation: &dir}, snapshot)
	for _, forbidden := range []string{"python.exe", "node.exe", "msedge.exe", "powershell.exe"} {
		if slices.Contains(bundledCtx.exes, forbidden) {
			t.Errorf("generic runtime/tool %q entered c.exes: %v", forbidden, bundledCtx.exes)
		}
	}
	if !slices.Contains(bundledCtx.exes, "custom_unique_app.exe") {
		t.Fatalf("unique app exe missing from c.exes: %v", bundledCtx.exes)
	}
}

func TestWindowsResidualUninstallerLeftoverAndSystemTasksGuards(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "Installed", "FixtureApp")
	residualFixtureWrite(t, filepath.Join(install, "fixture.exe"), "app")

	// Shared parent directory holding an uninstaller plus unrelated software must
	// never be claimed as a Certain whole-directory ResidualUninstallerLeftover.
	sharedDir := filepath.Join(root, "SharedTools")
	sharedUninst := filepath.Join(sharedDir, "uninstall_fixture.exe")
	residualFixtureWrite(t, sharedUninst, "uninst")
	residualFixtureWrite(t, filepath.Join(sharedDir, "other_tool.exe"), "other")

	// An app name in an external parent directory is insufficient evidence.
	dedicatedDir := filepath.Join(root, "FixtureApp Uninstaller")
	dedicatedUninst := filepath.Join(dedicatedDir, "unins000.exe")
	residualFixtureWrite(t, dedicatedUninst, "uninst")

	// Task XML referencing unexpanded %SystemRoot%\System32\fixture.exe must be
	// treated as a Windows system file and never claimed by exe name.
	tasks := filepath.Join(root, "Windows", "System32", "Tasks")
	residualFixtureWrite(t, filepath.Join(tasks, "SystemRootTask"), `<Command>%SystemRoot%\System32\fixture.exe</Command>`)

	roots := windowsResidualRoots{data: []string{filepath.Join(root, "data")}, system: filepath.Join(root, "Windows")}
	appShared := InstalledApp{Name: "FixtureApp", InstallLocation: &install, UninstallString: &sharedUninst}
	resShared, err := scanWindowsAppResiduals(context.Background(), appShared, newWindowsResidualFixture(), roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range resShared.Items {
		if item.Source == ResidualUninstallerLeftover && cleaner.Norm(item.Kind.Path) == cleaner.Norm(sharedDir) {
			t.Fatalf("shared uninstaller parent directory claimed wholesale: %+v", item)
		}
		if item.Kind.Type == ResidualScheduledTask && strings.Contains(item.Kind.Path, "SystemRootTask") {
			t.Fatalf("unexpanded %%SystemRoot%% task claimed by exe name: %+v", item)
		}
	}

	appDedicated := InstalledApp{Name: "FixtureApp", InstallLocation: &install, UninstallString: &dedicatedUninst}
	resDedicated, err := scanWindowsAppResiduals(context.Background(), appDedicated, newWindowsResidualFixture(), roots)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(resDedicated.Items, func(i ResidualItem) bool {
		return i.Source == ResidualUninstallerLeftover && i.Confidence == Possible && i.Kind.Type == ResidualFile && cleaner.Norm(i.Kind.Path) == cleaner.Norm(dedicatedUninst)
	}) {
		t.Fatalf("external uninstaller file missing: %+v", resDedicated.Items)
	}
}

func TestWindowsResidualRejectsForeignEnvSegmentsAndRunArguments(t *testing.T) {
	c := windowsResidualTestContext(t, "ExampleApp")
	c.install = `c:\program files\exampleapp`
	c.exes = []string{"example.exe"}
	f := serviceEnvironmentFixture{newWindowsResidualFixture()}
	f.values["HKCU:Environment"] = map[string]string{
		"EXAMPLE_SHARED_TOOLS":  `C:\Program Files\ExampleApp\bin;D:\Other\example.exe`,
		"EXAMPLE_ESCAPED_TOOLS": `C:\Program Files\ExampleApp\bin;C:\Program Files\ExampleApp\..\Other`,
		"EXAMPLE_TOOLS":         `%ProgramFiles%\ExampleApp\bin;C:\Program Files\ExampleApp\tools`,
	}
	f.values["HKLM:"+c.anchor("run_keys")] = map[string]string{
		"BackupAgent":     `C:\OtherVendor\backup.exe --include "%ProgramFiles%\ExampleApp\data"`,
		"IndexAgent":      `C:\OtherVendor\index.exe --include "C:\Program Files\ExampleApp\data"`,
		"OtherExampleExe": `C:\OtherVendor\example.exe`,
		"OwnedStartup":    `"%ProgramFiles%\ExampleApp\example.exe" --quiet`,
	}
	var names []string
	for _, item := range scanWindowsResidualRegistry(context.Background(), InstalledApp{Name: "ExampleApp"}, c, f) {
		if item.Source == ResidualUserEnvEntry || item.Source == ResidualStartupEntry {
			names = append(names, item.Kind.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"EXAMPLE_TOOLS", "OwnedStartup"}) {
		t.Fatalf("environment and Run values claimed: %v", names)
	}
}

func TestWindowsResidualUninstallerRequiresDirectoryOwnership(t *testing.T) {
	root := t.TempDir()
	guid := "{12345678-1234-1234-1234-1234567890AB}"
	for _, name := range []string{guid, "ExampleApp Helpers"} {
		parent := filepath.Join(root, name)
		exe := filepath.Join(parent, "uninstall.exe")
		residualFixtureWrite(t, exe, "uninstaller")
		residualFixtureWrite(t, filepath.Join(parent, "shared.exe"), "other")
		app := InstalledApp{Name: "ExampleApp", RegistrySubpath: `SOFTWARE\Example\ExampleApp`, UninstallString: &exe}
		c := windowsResidualTestContext(t, app.Name)
		items := scanWindowsResidualFiles(context.Background(), app, c, newWindowsResidualFixture(), windowsResidualRoots{})
		if len(items) != 1 || items[0].Kind.Type != ResidualFile || items[0].Kind.Path != exe || items[0].Confidence != Possible {
			t.Errorf("expected only the uninstaller file in %s: %+v", name, items)
		}
	}
}
