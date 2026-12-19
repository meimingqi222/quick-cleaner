package cleaner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestNormAndBoundary(t *testing.T) {
	for input, want := range map[string]string{`C:/Users/ÖMER/`: `c:\users\ömer`, "D:/İ/Σ/": "d:\\i\u0307\\σ", `C:/用户/文档`: `c:\用户\文档`, "/": "", `C:/a/../b`: `c:\a\..\b`} {
		if got := Norm(input); got != want {
			t.Errorf("Norm(%q)=%q want %q", input, got, want)
		}
	}
	if !atOrUnder(`c:\a\b`, `c:\a`) || atOrUnder(`c:\ab`, `c:\a`) {
		t.Fatal("component boundary")
	}
	for _, n := range []string{"$MFTMirr", "DumpStack.log.tmp", "PAGEFILE.SYS", "System Volume Information"} {
		if !IsNTFSMetaName(n) {
			t.Error(n)
		}
	}
	if IsNTFSMetaName("notes.txt") {
		t.Fatal("ordinary name")
	}
}
func TestWindowsSafetyPolicy(t *testing.T) {
	p := newSafetyPolicy("windows", `Z:\Windows`, `C:\Users\Ömer`, `C:\Users\Admin`, `C:\Users\Public`, []string{`Q:\OneDrive\桌面`})
	for _, path := range []string{
		`C:\`, `Z:\Windows`, `Z:\Windows\Temp`, `Z:\Windows\System32foo`, `Z:\Windows\explorer.exe`, `Z:\Windows\Logs`, `Z:\Windows\SystemTemp`, `Z:\Windows\SoftwareDistribution\Download`, `Z:\Windows\System32\drivers`, `Z:\Windows\Installer`, `Z:\Windows\Installer\patch.msp`, `Z:\Windows\Installer\sub\app.msi`, `Z:\Windows\SystemApps\Shell`,
		`D:\System Volume Information\x`, `C:\Program Files`, `C:\ProgramData`,
		`C:\Program Files\Common Files`, `C:\Program Files (x86)\Common Files`,
		`C:\Program Files\WindowsApps`, `C:\Program Files\WindowsApps\OpenAI.Codex_1.0\app.exe`,
		`C:\Program Files\Windows Defender\MsMpEng.exe`, `C:\Program Files\WindowsPowerShell\Modules`,
		`C:\ProgramData\Microsoft`, `C:\ProgramData\Package Cache`,
		`D:\Users\Other\AppData\LocalLow`, `C:\Users\Ömer\AppData\Local\Programs`, `C:\Users\Ömer\AppData\Local\Packages`,
		`C:\Users\Ömer\AppData\Local\Microsoft`, `C:\Users\Ömer\AppData\Roaming\Microsoft`,
		`C:\Users\Ömer\AppData\Roaming\Microsoft\Windows\Start Menu\Programs`,
		`C:\Users\ÖMER\Desktop`, `C:\Users\Admin\Documents`, `C:\Users\Public\Libraries`, `Q:\OneDrive\桌面`,
	} {
		if !p.protected(path, false) {
			t.Errorf("not protected: %s", path)
		}
	}
	for _, path := range []string{
		`Z:\Windows\Temp\a.tmp`,
		`C:\Program Files\Vendor`, `C:\Program Files\Common Files\MyVendor\App`,
		`C:\ProgramData\Package Cache\{12345678-1234-1234-1234-1234567890AB}`,
		`D:\Users\Other\AppData\Local\Temp`, `C:\Users\Ömer\AppData\Local\Programs\MyApp`,
		`C:\Users\Ömer\AppData\Local\Packages\Vendor.App_123`, `C:\Users\Ömer\AppData\Local\Microsoft\Edge\Cache`,
		`C:\Users\Other\appdata2`, `C:\stuff\appdata`, `Q:\OneDrive\桌面\child`, `C:\Users\Public\Desktop\Vendor`,
	} {
		if p.protected(path, false) {
			t.Errorf("overprotected: %s", path)
		}
	}
	if p.protected(`Z:\Windows\Temp`, true) || !p.protected(`Z:\Windows\System32`, true) || !p.systemRoot(`C:\Users`) {
		t.Fatal("contents/root parity")
	}
	for _, path := range []string{`C:\Program Files\Vendor\app.dll`, `C:\Program Files (x86)\Vendor`, `Z:\Windows\Installer\patch.msp`, `Z:\Windows\SoftwareDistribution\Download\update.cab`} {
		if !p.systemManagedLocation(path) {
			t.Errorf("system-managed location not recognized: %s", path)
		}
	}
	for _, path := range []string{`C:\Users\Admin\Downloads\setup.exe`, `C:\stuff\large.bin`, `Z:\Windows\Temp\a.tmp`} {
		if p.systemManagedLocation(path) {
			t.Errorf("ordinary file misclassified as system-managed: %s", path)
		}
	}
}
func TestMacSafetyPolicy(t *testing.T) {
	p := newSafetyPolicy("darwin", `C:\Windows`, "/Users/Alice", "", "", nil)
	for _, path := range []string{"/System/Library", "/Library/Fonts", "/Applications/Foo.app", "/usr/local/bin", "/private/var/db/receipts/x", "/Users/Alice", "/Users/Alice/Library", "/Users/Alice/Library/Application Support"} {
		if !p.protected(path, false) {
			t.Error(path)
		}
	}
	for _, path := range []string{"/Users/Alice/Library/Caches", "/Users/Alice/Library/Application Support/Vendor", "/private/var/folders/x", "/LibraryExtra/x", "/Volumes/Backup/photo.jpg"} {
		if p.protected(path, false) {
			t.Error(path)
		}
	}
	for _, path := range []string{"/Volumes/Recovery", "/Volumes/Recovery/60312/usr/standalone", "/Volumes/Preboot/boot", "/private/var/vm/sleepimage"} {
		if !p.protected(path, false) {
			t.Error(path)
		}
	}
	for _, parent := range elevatedParents {
		path := filepath.ToSlash(parent)
		path = "/" + path[1:]
		path = replaceBackslashes(path) + "/org.vendor"
		if !p.elevated(path) {
			t.Error(path)
		}
	}
	for _, path := range []string{"/Library", "/Library/Application Support", "/Library/Application Support/vendor/child", "/Library/Extensions/a.kext", "/Library/Caches/com.apple.TCC", "/Library/Preferences/SystemConfiguration", "/Library/Application Support/CrashReporter", "/Library/Caches/Keychains"} {
		if p.elevated(path) {
			t.Error(path)
		}
	}
	root := "/Users/Alice/Library/Application Support"
	if p.underAppSupport(root) || !p.underAppSupport(root+"/Vendor") || p.underAppSupport(root+"Extra/x") {
		t.Fatal("strict app support boundary")
	}
}
func replaceBackslashes(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] == '\\' {
			b[i] = '/'
		}
	}
	return string(b)
}
func buildProjectFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if !IsDevelopmentInstallationPath(root) {
		return root
	}
	// Windows TEMP normally lives in AppData, which production discovery must
	// reject. Put only these isolated project fixtures outside that boundary.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err = os.MkdirTemp(home, ".quickcleaner-test-project-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	return root
}

func TestOwnershipAndManagedWorktrees(t *testing.T) {
	for _, path := range []string{"/Applications/Foo.app/build", "C:/Users/A/AppData/Local/build", "/Users/a/.nvm/build", "/opt/lib/node_modulesX/build", "/Users/a/.local/share/uv/tools/tool/build"} {
		if !IsDevelopmentInstallationPath(path) {
			t.Error(path)
		}
	}
	// Windows TEMP is under AppData, which is an installation boundary.
	base := buildProjectFixture(t)
	child := filepath.Join(base, "project", "build")
	if IsDevelopmentInstallationPath(child) {
		t.Fatal("ordinary checkout")
	}
	if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(base, "project", "pyvenv.cfg")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !IsDevelopmentInstallationPath(child) {
		t.Fatal("venv ownership")
	}
	work := filepath.Join(base, "workspace")
	target := filepath.Join(work, "subagent-worktrees", "child")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if IsManagedAgentWorktree(target) {
		t.Fatal("unmanaged")
	}
	if err := os.WriteFile(filepath.Join(work, "runtime.sqlite"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !IsManagedAgentWorktree(target) || !IsContentsProtected(target) {
		t.Fatal("managed protection")
	}
	// A non-directory workspace makes marker lookup fail with ENOTDIR, not NotFound.
	// Windows reports ERROR_PATH_NOT_FOUND there, which is a true absence.
	if runtime.GOOS == "windows" {
		return
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !IsManagedAgentWorktree(filepath.Join(file, "subagent-worktrees", "child")) {
		t.Fatal("unknown marker must fail closed")
	}
}
func TestElevatedRejectsSymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Skip(err)
	}
	p := newSafetyPolicy("darwin", "", "", "", "", nil)
	// Extend the same real policy's parent list to isolate link rejection on a disposable filesystem.
	old := elevatedParents
	elevatedParents = append(append([]string{}, old...), Norm(filepath.Dir(link)))
	defer func() { elevatedParents = old }()
	if p.elevated(filepath.ToSlash(link)) {
		t.Fatal("symlink accepted")
	}
	if !p.elevated(filepath.ToSlash(filepath.Join(filepath.Dir(link), "missing"))) {
		t.Fatal("missing lexical target should pass")
	}
}

func TestRepairAccessScopeAndWindowsContents(t *testing.T) {
	p := newSafetyPolicy("windows", "C:/Windows", "C:/Users/A", "", "", nil)
	for _, root := range []string{"Temp", "SystemTemp", "Logs", "SoftwareDistribution/Download"} {
		path := "C:/Windows/" + root
		if !p.protected(path, false) || p.protected(path, true) || p.protected(path+"/file", false) {
			t.Error(path)
		}
	}
	for _, path := range []string{"C:/Windows/Installer/foo.msi", "C:/Windows/WinSxS/Temp", "C:/Windows/System32/Logs", "C:/Windows/SoftwareDistribution/DataStore", "C:/Windows/TempOther", "C:/Windows/unknown.dll"} {
		if !p.protected(path, true) || !p.protected(path, false) {
			t.Error(path)
		}
	}
	for _, path := range []string{"C:/Windows/Temp/x", "C:/Users/A/Documents/logs/x", "C:/Users/B/AppData/Local/Temp/x", "C:/Users/A/AppData/Local/Temp", "C:/Program Files/App/Cache/x"} {
		if p.repairable(path) {
			t.Errorf("unsafe ACL repair: %s", path)
		}
	}
	for _, path := range []string{"C:/Users/A/.workbuddy/logs/old", "C:/Users/A/AppData/Local/Temp/x"} {
		if !p.repairable(path) {
			t.Errorf("lost ACL recovery: %s", path)
		}
	}
}

func TestAgePolicyLimitedToTrustedWindowsRoots(t *testing.T) {
	p := newSafetyPolicy("windows", "Z:/Windows", "C:/Users/A", "", "", nil)
	now := time.Now()
	for path, hours := range map[string]int{"Z:/Windows/Temp": 24, "C:/Users/A/AppData/Local/Temp": 24, "Z:/Windows/SystemTemp": 24, "Z:/Windows/SoftwareDistribution/Download": 168, "C:/Users/A/Documents/Temp": 0, "Z:/Windows/Logs": 0} {
		want := int64(0)
		if hours > 0 {
			want = now.Add(-time.Duration(hours) * time.Hour).Unix()
		}
		if got := p.contentsCutoff(path, now); got != want {
			t.Error(path, got, want)
		}
	}
}
