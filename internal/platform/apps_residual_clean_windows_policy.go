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
