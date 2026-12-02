package platform

import (
	"errors"
	"testing"
)

func TestWindowsResidualCleanTaskConfinement(t *testing.T) {
	for _, name := range []string{`\Vendor\Task`, `Vendor/Task`, `Task`} {
		if _, ok := residualCleanTaskRelative(name); !ok {
			t.Errorf("valid task rejected: %q", name)
		}
	}
	for _, name := range []string{"", `\`, `C:\Task`, `\Vendor\..\Task`, `\Vendor\.\Task`, `\Vendor\\Task`, "/Task", "Task\x00suffix", "Task\n"} {
		if relative, ok := residualCleanTaskRelative(name); ok {
			t.Errorf("unconfined task accepted: %q -> %q", name, relative)
		}
	}
}

func TestWindowsResidualCleanRegistrySyntax(t *testing.T) {
	for _, path := range []string{`Environment`, `SOFTWARE\Vendor\App`, `SYSTEM\CurrentControlSet\Services\Svc`} {
		if !residualCleanRegistryPath(path) {
			t.Errorf("valid key rejected: %q", path)
		}
	}
	for _, path := range []string{"", `\SOFTWARE`, `SOFTWARE\`, `SOFTWARE\\Vendor`, `SOFTWARE/Other`, `SOFTWARE\..\Other`, "key\x00suffix"} {
		if residualCleanRegistryPath(path) {
			t.Errorf("invalid key accepted: %q", path)
		}
	}
}

func TestWindowsResidualCleanProcessPathBoundaries(t *testing.T) {
	roots := []string{`C:\Apps\Selected\`}
	for _, image := range []string{`c:\apps\selected\bin\app.exe`, `C:/Apps/Selected/app.exe`, `C:\Apps\Selected`} {
		if !residualCleanProcessWithin(image, roots) {
			t.Errorf("selected process not matched: %q", image)
		}
	}
	for _, image := range []string{`C:\Apps\SelectedOther\app.exe`, `C:\Apps\Other\app.exe`, "app.exe", `C:\Apps\Selected-old.exe`} {
		if residualCleanProcessWithin(image, roots) {
			t.Errorf("unrelated process authorized: %q", image)
		}
	}
	if residualCleanProcessWithin(`C:\Windows\system.exe`, []string{`C:\`}) {
		t.Fatal("drive root authorized termination")
	}
}

func TestWindowsResidualCleanProtectsSystemServices(t *testing.T) {
	protectedImages := []struct {
		raw, expanded string
	}{
		{`%SystemRoot%\System32\svchost.exe -k LocalService -p`, ""},
		{`%SystemRoot%\System32\svchost.exe -k LocalService -p`, `C:\WINDOWS\System32\svchost.exe -k LocalService -p`},
		{`%windir%\System32\lsass.exe`, ""},
		{`\SystemRoot\System32\drivers\afd.sys`, ""},
		{`System32\drivers\ACPI.sys`, ""},
		{`SysWOW64\svchost.exe -k LocalService`, ""},
		{`\??\C:\Windows\System32\drivers\mssecflt.sys`, ""},
		{`C:\Windows\servicing\TrustedInstaller.exe`, ""},
		{`C:\Windows\Microsoft.NET\Framework64\v4.0.30319\SMSvcHost.exe`, ""},
		{`"C:\Program Files\..\Windows\Microsoft.NET\Framework64\v4.0.30319\SMSvcHost.exe"`, ""},
		{`svchost.exe -k netsvcs`, ""},
		{`C:\ThirdParty\helper.exe`, `D:\Windows\System32\helper.exe`},
	}
	for _, tc := range protectedImages {
		if !IsProtectedWindowsServiceImage(tc.raw, tc.expanded) {
			t.Errorf("protected Windows service image missed: raw=%q expanded=%q", tc.raw, tc.expanded)
		}
	}

	thirdPartyImages := []string{
		`"C:\Program Files (x86)\Acme\LicenseTools\bin\service.exe" -z`,
		`C:\Program Files\Acme\LicenseTools\bin\service.exe -z`,
		`"C:\Program Files\MyApp\svc.exe" --sys C:\Windows\System32\cmd.exe`,
		`"C:\Program Files\WindowsApps\Example.Tools_1.0.0.0_x64__examplepublisher\app\worker.exe"`,
		`D:\Program Files\Example\Utility\Application\service.exe`,
		`c:\apps\fixture\svc.exe`,
		`C:\Windows\..\ThirdParty\svc.exe`,
	}
	for _, img := range thirdPartyImages {
		if IsProtectedWindowsServiceImage(img, img) {
			t.Errorf("third-party service image wrongly rejected: %q", img)
		}
	}
	// WindowsResidualReader.Expand strips only a leading quote when arguments follow.
	if IsProtectedWindowsServiceImage(
		`"C:\Program Files\MyApp\svc.exe" --sys C:\Windows\System32\cmd.exe`,
		`c:\program files\myapp\svc.exe" --sys c:\windows\system32\cmd.exe`,
	) {
		t.Fatal("third-party service with trimmed leading quote and system arg wrongly rejected")
	}

	if key, ok := windowsServiceRegistryKey("HKLM", `SYSTEM\CurrentControlSet\Services\LicenseManager`, false); !ok || key != `SYSTEM\CurrentControlSet\Services\LicenseManager` {
		t.Fatalf("service root key not recognized: %q %v", key, ok)
	}
	if key, ok := windowsServiceRegistryKey("HKLM", `SYSTEM\ControlSet001\Services\LicenseManager\Parameters`, false); !ok || key != `SYSTEM\ControlSet001\Services\LicenseManager` {
		t.Fatalf("service descendant key not recognized: %q %v", key, ok)
	}
	if _, ok := windowsServiceRegistryKey("HKLM", `SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules`, true); ok {
		t.Fatal("single firewall rule value deletion wrongly blocked as service key")
	}
	if _, ok := windowsServiceRegistryKey("HKCU", `SYSTEM\CurrentControlSet\Services\LicenseManager`, false); ok {
		t.Fatal("HKCU key wrongly treated as HKLM service key")
	}

	// Protected ImagePath, protected ServiceDll, and unreadable inspection must
	// all fail closed; missing or third-party services remain allowed.
	if err := checkProtectedWindowsService("HKLM", `SYSTEM\CurrentControlSet\Services\LicenseManager`, false, func(string) (string, string, string, string, bool, error) {
		return `%SystemRoot%\System32\svchost.exe -k LocalService -p`, "", "", "", true, nil
	}); err == nil {
		t.Fatal("allowed mutation of svchost system service")
	}
	if err := checkProtectedWindowsService("HKLM", `SYSTEM\CurrentControlSet\Services\CustomHosted`, false, func(string) (string, string, string, string, bool, error) {
		return `C:\ThirdParty\host.exe`, "", `%SystemRoot%\System32\LicenseManagerSvc.dll`, "", true, nil
	}); err == nil {
		t.Fatal("allowed mutation of service hosting system ServiceDll")
	}
	if err := checkProtectedWindowsService("HKLM", `SYSTEM\CurrentControlSet\Services\ProtectedAcl`, false, func(string) (string, string, string, string, bool, error) {
		return "", "", "", "", false, errors.New("access denied")
	}); err == nil {
		t.Fatal("inspection error failed open instead of refusing")
	}
	if err := checkProtectedWindowsService("HKLM", `SYSTEM\CurrentControlSet\Services\GoneSvc`, false, func(string) (string, string, string, string, bool, error) {
		return "", "", "", "", false, nil
	}); err != nil {
		t.Fatalf("missing service unexpectedly rejected: %v", err)
	}
	if err := checkProtectedWindowsService("HKLM", `SYSTEM\CurrentControlSet\Services\FixtureSvc`, false, func(string) (string, string, string, string, bool, error) {
		return `C:\Apps\Fixture\svc.exe`, `c:\apps\fixture\svc.exe`, "", "", true, nil
	}); err != nil {
		t.Fatalf("third-party service unexpectedly rejected: %v", err)
	}
}

func TestWindowsResidualCleanProtectsSystemRegistryEnvAndTasks(t *testing.T) {
	for _, envName := range []string{"Path", "PATH", "PATHEXT", "TEMP", "TMP", "PSModulePath", "COMSPEC", "OneDrive", "PYTHONPATH", "NODE_PATH"} {
		if !IsProtectedWindowsUserEnvVar(envName) {
			t.Errorf("protected env var missed: %q", envName)
		}
		if !IsProtectedWindowsRegistryValue("HKCU", "Environment", envName, true) {
			t.Errorf("protected HKCU\\Environment value missed: %q", envName)
		}
	}
	if IsProtectedWindowsUserEnvVar("OLLAMA_HOME") || IsProtectedWindowsRegistryValue("HKCU", "Environment", "OLLAMA_HOME", true) {
		t.Fatal("app-specific env var wrongly blocked")
	}

	protectedKeys := []string{
		`SOFTWARE`,
		`SOFTWARE\Classes`,
		`SOFTWARE\Policies`,
		`SOFTWARE\Clients`,
		`SOFTWARE\ODBC`,
		`SOFTWARE\OpenSSH`,
		`SOFTWARE\Microsoft`,
		`SOFTWARE\Windows`,
		`SOFTWARE\WOW6432Node`,
		`SOFTWARE\WOW6432Node\Classes`,
		`SOFTWARE\WOW6432Node\Policies`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Run`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`,
		`SOFTWARE\Classes\CLSID`,
		`SYSTEM\CurrentControlSet\Services`,
		`SYSTEM\ControlSet001\Control`,
	}
	for _, key := range protectedKeys {
		if !IsProtectedWindowsRegistryKey("HKLM", key, false) {
			t.Errorf("protected system registry key missed: %q", key)
		}
	}
	allowedKeys := []string{
		`SOFTWARE\FixtureVendor\FixtureApp`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\FixtureApp`,
		`SOFTWARE\Classes\CLSID\{12345678-1234-1234-1234-1234567890AB}`,
		`SOFTWARE\Microsoft\Tracing\FixtureApp_RASAPI32`,
		`SOFTWARE\Microsoft\RADAR\HeapLeakDetection\DiagnosedApplications\fixture.exe`,
	}
	for _, key := range allowedKeys {
		if IsProtectedWindowsRegistryKey("HKLM", key, false) {
			t.Errorf("valid app registry key wrongly blocked: %q", key)
		}
	}
	// Value deletions under shared keys (such as Run or FirewallRules) are not
	// whole-key deletions and remain allowed unless explicitly protected.
	if IsProtectedWindowsRegistryKey("HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, true) {
		t.Fatal("Run value deletion wrongly blocked as whole key")
	}

	if !IsProtectedWindowsTask(`\Microsoft\Windows\UpdateOrchestrator\Schedule Scan`) {
		t.Fatal("built-in Microsoft\\Windows task not protected")
	}
	if IsProtectedWindowsTask(`\Vendor\FixtureTask`) {
		t.Fatal("third-party task wrongly protected")
	}
}
