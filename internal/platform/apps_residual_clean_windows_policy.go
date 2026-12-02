package platform

import (
	"errors"
	"os"
	"path"
	"strings"
)

func residualCleanTaskRelative(name string) (string, bool) {
	text := strings.ReplaceAll(strings.TrimLeft(name, `\`), "/", `\`)
	if text == "" || strings.ContainsAny(text, ":\x00\r\n") {
		return "", false
	}
	for _, part := range strings.Split(text, `\`) {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return text, true
}

func residualCleanRegistryPath(path string) bool {
	if path == "" || strings.ContainsAny(path, "/\x00\r\n") || strings.HasPrefix(path, `\`) || strings.HasSuffix(path, `\`) {
		return false
	}
	for _, part := range strings.Split(path, `\`) {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func residualCleanProcessWithin(image string, roots []string) bool {
	image = strings.ReplaceAll(strings.ToLower(image), "/", `\`)
	for _, root := range roots {
		root = strings.TrimRight(strings.ReplaceAll(strings.ToLower(root), "/", `\`), `\`)
		if len(root) > 3 && (image == root || strings.HasPrefix(image, root+`\`)) {
			return true
		}
	}
	return false
}

// IsProtectedWindowsServiceImage reports whether a Windows service ImagePath or
// Parameters\ServiceDll points to the Windows directory, a kernel/system driver
// location, or an OS service host such as svchost.exe. Both raw and expanded
// forms are checked so unexpanded %SystemRoot% values and NT \SystemRoot\ paths
// cannot slip past residual matching or registry deletion.
func IsProtectedWindowsServiceImage(raw, expanded string) bool {
	sysRoot := windowsSystemRootNorm()
	for _, candidate := range []string{raw, expanded} {
		img := WindowsServiceImagePath(candidate)
		if img == "" {
			continue
		}
		if isProtectedWindowsImageNormalized(img, sysRoot) {
			return true
		}
	}
	return false
}

func windowsSystemRootNorm() string {
	root := strings.TrimSpace(os.Getenv("SystemRoot"))
	if root == "" {
		root = `C:\Windows`
	}
	return strings.TrimRight(strings.ReplaceAll(asciiLowerASCII(root), "/", `\`), `\`)
}

func asciiLowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// WindowsServiceImagePath returns the image without its command-line arguments.
func WindowsServiceImagePath(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, `"`) {
		rest := text[1:]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			text = rest[:end]
		} else {
			text = rest
		}
	} else {
		lower := asciiLowerASCII(text)
		cut := -1
		for _, ext := range []string{".exe", ".sys", ".dll", ".com", ".bat", ".cmd"} {
			for offset := 0; offset <= len(lower)-len(ext); {
				idx := strings.Index(lower[offset:], ext)
				if idx < 0 {
					break
				}
				end := offset + idx + len(ext)
				if end == len(lower) || lower[end] == ' ' || lower[end] == '\t' || lower[end] == '"' {
					if cut < 0 || end < cut {
						cut = end
					}
					break
				}
				offset = end
			}
		}
		if cut >= 0 {
			text = text[:cut]
		} else if sp := strings.IndexAny(text, " \t"); sp >= 0 {
			text = text[:sp]
		}
	}
	text = strings.TrimSpace(text)
	text = strings.ReplaceAll(asciiLowerASCII(text), "/", `\`)
	for {
		if rest, ok := strings.CutPrefix(text, `\??\`); ok {
			text = rest
		} else if rest, ok := strings.CutPrefix(text, `\\?\`); ok {
			text = rest
		} else {
			break
		}
	}
	text = strings.TrimSpace(text)
	if len(text) >= 3 && text[1:3] == `:\` {
		// path.Clean must see the drive root as a separator, not as a component.
		tail := path.Clean(strings.ReplaceAll(text[2:], `\`, "/"))
		text = text[:2] + strings.ReplaceAll(tail, "/", `\`)
	}
	return text
}

func isProtectedWindowsImageNormalized(img, sysRoot string) bool {
	if strings.HasPrefix(img, `%systemroot%\`) ||
		strings.HasPrefix(img, `%windir%\`) ||
		strings.HasPrefix(img, `\systemroot\`) ||
		strings.HasPrefix(img, `system32\`) ||
		strings.HasPrefix(img, `syswow64\`) {
		return true
	}
	if sysRoot != "" && (img == sysRoot || strings.HasPrefix(img, sysRoot+`\`)) {
		return true
	}
	if len(img) >= 11 && img[0] >= 'a' && img[0] <= 'z' && img[1] == ':' && strings.HasPrefix(img[2:], `\windows\`) {
		return true
	}
	if strings.Contains(img, `\windows\system32\`) ||
		strings.Contains(img, `\windows\syswow64\`) ||
		strings.Contains(img, `\windows\winsxs\`) ||
		strings.Contains(img, `\windows\servicing\`) {
		return true
	}
	if !strings.Contains(img, `\`) {
		switch img {
		case "svchost.exe", "lsass.exe", "services.exe", "wininit.exe",
			"csrss.exe", "smss.exe", "dllhost.exe", "msiexec.exe",
			"rundll32.exe", "trustedinstaller.exe", "spoolsv.exe":
			return true
		}
	}
	return false
}

// windowsServiceRegistryKey reports whether a registry key mutation targets a
// Windows service key (or any descendant such as Parameters) under
// HKLM\SYSTEM\{CurrentControlSet,ControlSet*}\Services\<name>. Value mutations
// (such as removing a single FirewallRules entry) are not service key deletions.
func windowsServiceRegistryKey(root, path string, value bool) (string, bool) {
	if value || (root != "HKLM" && root != "HKLM32") || !residualCleanRegistryPath(path) {
		return "", false
	}
	parts := strings.Split(path, `\`)
	if len(parts) < 4 {
		return "", false
	}
	if !strings.EqualFold(parts[0], "SYSTEM") || !strings.EqualFold(parts[2], "Services") {
		return "", false
	}
	cs := asciiLowerASCII(parts[1])
	if cs != "currentcontrolset" && !strings.HasPrefix(cs, "controlset") {
		return "", false
	}
	return parts[0] + `\` + parts[1] + `\` + parts[2] + `\` + parts[3], true
}

func checkProtectedWindowsService(root, path string, value bool, inspect func(serviceKey string) (rawImage, expandedImage, rawDLL, expandedDLL string, found bool, err error)) error {
	serviceKey, ok := windowsServiceRegistryKey(root, path, value)
	if !ok {
		return nil
	}
	rawImage, expandedImage, rawDLL, expandedDLL, found, err := inspect(serviceKey)
	if err != nil {
		return errors.New("Cannot verify Windows service safety before mutation; refused")
	}
	if !found {
		return nil
	}
	if IsProtectedWindowsServiceImage(rawImage, expandedImage) || IsProtectedWindowsServiceImage(rawDLL, expandedDLL) {
		return errors.New("Refusing to modify protected Windows system service")
	}
	return nil
}

// IsProtectedWindowsUserEnvVar reports whether an HKCU\Environment value name
// is a Windows system or multi-program shared environment variable (such as
// Path, TEMP, or PATHEXT) that must never be deleted as a whole value during
// single-app residual cleanup.
func IsProtectedWindowsUserEnvVar(name string) bool {
	switch asciiLowerASCII(strings.TrimSpace(name)) {
	case "path", "pathext", "temp", "tmp", "psmodulepath", "comspec",
		"windir", "systemroot", "userprofile", "homedrive", "homepath",
		"appdata", "localappdata", "programdata", "programfiles", "programfiles(x86)",
		"commonprogramfiles", "commonprogramfiles(x86)", "public", "os",
		"processor_architecture", "number_of_processors", "username", "userdomain",
		"computername", "logonserver", "onedrive", "onedriveconsumer", "onedrivecommercial",
		"pythonpath", "node_path", "classpath", "include", "lib", "libpath":
		return true
	}
	return false
}

// IsProtectedWindowsRegistryValue reports whether a registry value deletion
// targets a protected shared Windows value (for example HKCU\Environment\Path).
func IsProtectedWindowsRegistryValue(root, path, name string, value bool) bool {
	return value && root == "HKCU" && IsWindowsUserEnvironmentKey(path) && IsProtectedWindowsUserEnvVar(name)
}

// IsWindowsUserEnvironmentKey matches the registry path for user environment values.
func IsWindowsUserEnvironmentKey(path string) bool {
	return strings.EqualFold(path, "Environment")
}

// IsProtectedWindowsRegistryKey reports whether a recursive key deletion targets
// a top-level Windows registry hive section, system namespace, or shared anchor
// key itself (such as SOFTWARE\Classes, SOFTWARE\Policies, or ...\Uninstall).
// Deleting a specific application child key under those anchors remains allowed.
func IsProtectedWindowsRegistryKey(root, path string, value bool) bool {
	if value || !residualCleanRegistryPath(path) {
		return false
	}
	norm := asciiLowerASCII(path)
	switch norm {
	case "software", "system", "environment", "control panel", "appevents",
		"console", "keyboard layout", "network", "printers", "volatile environment",
		"hardware", "sam", "security":
		return true
	}
	// Normalize SOFTWARE\WOW6432Node\<rest> to SOFTWARE\<rest> so both views
	// share the exact same protected anchor set.
	if rest, ok := strings.CutPrefix(norm, `software\wow6432node`); ok {
		if rest == "" {
			return true
		}
		norm = "software" + rest
	}
	switch norm {
	case `software\microsoft`, `software\windows`, `software\classes`,
		`software\policies`, `software\clients`, `software\registeredapplications`,
		`software\odbc`, `software\openssh`, `software\default`,
		`software\classes\clsid`, `software\classes\typelib`,
		`software\classes\wow6432node`, `software\classes\wow6432node\clsid`,
		`software\classes\wow6432node\typelib`,
		`software\classes\*`, `software\classes\directory`, `software\classes\folder`,
		`software\classes\drive`, `software\classes\allfilesystemobjects`, `software\classes\lnkfile`,
		`software\microsoft\windows`, `software\microsoft\windows\currentversion`,
		`software\microsoft\windows\currentversion\run`,
		`software\microsoft\windows\currentversion\runonce`,
		`software\microsoft\windows\currentversion\uninstall`,
		`software\microsoft\windows\currentversion\app paths`,
		`software\microsoft\windows\currentversion\installer`,
		`software\microsoft\windows\currentversion\installer\folders`,
		`software\microsoft\windows\currentversion\explorer`,
		`software\microsoft\windows\currentversion\shell extensions`,
		`software\microsoft\windows\currentversion\shell extensions\approved`,
		`software\microsoft\windows nt`, `software\microsoft\windows nt\currentversion`,
		`software\microsoft\tracing`, `software\microsoft\radar`,
		`software\microsoft\radar\heapleakdetection`,
		`software\microsoft\radar\heapleakdetection\diagnosedapplications`:
		return true
	}
	if rest, ok := strings.CutPrefix(norm, `system\`); ok {
		cs, tail, hasTail := strings.Cut(rest, `\`)
		if cs == "currentcontrolset" || strings.HasPrefix(cs, "controlset") {
			if !hasTail {
				return true
			}
			switch tail {
			case "control", "services", "enum", "hardware profiles":
				return true
			}
		}
	}
	return false
}

// IsProtectedWindowsTask reports whether a scheduled task path resides under
// Microsoft's built-in \Microsoft\Windows\ subtree.
func IsProtectedWindowsTask(name string) bool {
	rel, ok := residualCleanTaskRelative(name)
	if !ok {
		return false
	}
	lower := asciiLowerASCII(rel)
	return lower == `microsoft\windows` || strings.HasPrefix(lower, `microsoft\windows\`)
}
