package residuals

import (
	"context"
	"crypto/sha256"
	"path"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func scanWindowsResidualRegistry(ctx context.Context, app InstalledApp, c windowsResidualContext, r windowsResidualReader) []ResidualItem {
	var out []ResidualItem
	key := func(root AppRegRoot, path string, source ResidualSource, confidence Confidence) {
		out = append(out, NewResidualItem(ResidualKind{Type: ResidualRegistryKey, Root: root, Path: path}, source, confidence))
	}
	value := func(root AppRegRoot, path, name string, source ResidualSource, confidence Confidence) {
		out = append(out, NewResidualItem(ResidualKind{Type: ResidualRegistryValue, Root: root, Path: path, Name: name}, source, confidence))
	}
	if !app.IsAppxPackage() && app.RegistrySubpath != "" && r.KeyExists(app.RegistryRoot.Label(), app.RegistrySubpath) {
		key(app.RegistryRoot, app.RegistrySubpath, ResidualUninstallEntry, Certain)
	}
	for _, root := range []AppRegRoot{AppHKCU, AppHKLM, AppHKLM32} {
		if ctx.Err() != nil {
			break
		}
		base := "SOFTWARE"
		if root == AppHKCU {
			base = "Software"
		}
		if root == AppHKLM32 {
			base += `\WOW6432Node`
		}
		if c.matchable() {
			var direct []string
			if !windowsResidualBlockedVendorNamespace(c.token, c) {
				direct = append(direct, base+`\`+c.token)
			}
			if IsSafeAppToken(c.publisher) && !windowsResidualBlockedVendorNamespace(c.publisher, c) {
				direct = append(direct, base+`\`+c.publisher+`\`+c.token)
			}
			for _, path := range direct {
				if r.KeyExists(root.Label(), path) {
					key(root, path, ResidualConfigRegKey, Certain)
				}
			}
			for _, name := range r.Subkeys(root.Label(), base) {
				if !strings.EqualFold(name, c.token) && !windowsResidualBlockedVendorNamespace(name, c) && c.matches(name) {
					key(root, base+`\`+name, ResidualLikelyConfigRegKey, Possible)
				}
			}
		}
		if c.install != "" {
			ownsKey := func(path string) bool {
				vals := r.Values(root.Label(), path)
				if !windowsRegistryValuesMention(vals, c) {
					return false
				}
				return !windowsRegistryKeyHasForeignProgram(vals, c)
			}
			for n, name := range r.Subkeys(root.Label(), base) {
				if n >= 1500 || ctx.Err() != nil {
					break
				}
				if windowsResidualBlockedVendorNamespace(name, c) {
					continue
				}
				p := base + `\` + name
				// A first-level key with subkeys may be a multi-product vendor
				// parent (Software\Tencent) whose siblings record no path or keep
				// it deeper, so only its matching children can be claimed; a
				// dedicated Software\<token> is already a direct config key.
				subkeys, err := r.SubkeysChecked(root.Label(), p)
				if err == nil && len(subkeys) == 0 && ownsKey(p) {
					key(root, p, ResidualVendorRegKey, Certain)
					continue
				}
				for n, child := range subkeys {
					if n >= 200 || ctx.Err() != nil {
						break
					}
					path := p + `\` + child
					if ownsKey(path) {
						key(root, path, ResidualVendorRegKey, Certain)
					}
				}
			}
		}
		for _, anchor := range c.list("run_keys") {
			for name, text := range r.Values(root.Label(), anchor) {
				expanded := r.Expand(text)
				if platform.IsProtectedWindowsServiceImage(text, expanded) {
					continue
				}
				if c.install != "" && cleaner.AtOrUnder(cleaner.Norm(platform.WindowsServiceImagePath(expanded)), c.install) {
					value(root, anchor, name, ResidualStartupEntry, Certain)
				} else if c.matches(name) {
					value(root, anchor, name, ResidualStartupEntry, Possible)
				}
			}
		}
		if root != AppHKCU {
			if anchor := c.anchor("app_paths_keys"); anchor != "" {
				for _, name := range r.Subkeys(root.Label(), anchor) {
					path := anchor + `\` + name
					target := strings.TrimSpace(r.Value(root.Label(), path, ""))
					expanded := r.Expand(target)
					if c.mentions(target) || c.mentions(expanded) {
						key(root, path, ResidualAppPathsEntry, Certain)
					} else if target == "" && slices.ContainsFunc(c.exes, func(exe string) bool { return strings.EqualFold(name, exe) }) {
						key(root, path, ResidualAppPathsEntry, Certain)
					}
				}
			}
		}
	}
	if anchor := c.anchor("user_environment_keys"); anchor != "" {
		for name, text := range r.Values("HKCU", anchor) {
			if platform.IsProtectedWindowsUserEnvVar(name) {
				continue
			}
			expanded := r.Expand(text)
			confidence := Certain
			if strings.Contains(expanded, ";") {
				if !windowsEnvListOwned(expanded, c.install) {
					continue
				}
			} else if !c.mentions(text) && !c.mentions(expanded) && !c.mentionsExe(text) {
				if !c.matches(name) {
					continue
				}
				confidence = Possible
			}
			kind := ResidualKind{Type: ResidualRegistryValue, Root: AppHKCU, Path: anchor, Name: name, windowsEnvValueHash: sha256.Sum256([]byte(text))}
			out = append(out, NewResidualItem(kind, ResidualUserEnvEntry, confidence))
		}
	}
	if anchor := c.anchor("service_keys"); anchor != "" && (c.install != "" || c.matchable()) {
		for _, name := range r.Subkeys("HKLM", anchor) {
			path := anchor + `\` + name
			image := r.Value("HKLM", path, "ImagePath")
			if image == "" {
				continue
			}
			expanded := r.Expand(image)
			// Never claim Windows system services, drivers, or svchost-hosted
			// services (e.g., LicenseManager matched by a third-party license manager).
			if platform.IsProtectedWindowsServiceImage(image, expanded) {
				continue
			}
			serviceDLL := r.Value("HKLM", path+`\Parameters`, "ServiceDll")
			if serviceDLL != "" && platform.IsProtectedWindowsServiceImage(serviceDLL, r.Expand(serviceDLL)) {
				continue
			}
			if c.install != "" && cleaner.AtOrUnder(cleaner.Norm(platform.WindowsServiceImagePath(expanded)), c.install) {
				key(AppHKLM, path, ResidualService, Certain)
			} else if c.matches(name) {
				key(AppHKLM, path, ResidualLikelyService, Possible)
			}
		}
	}
	if anchor := c.anchor("firewall_keys"); anchor != "" && c.install != "" {
		for name, text := range r.Values("HKLM", anchor) {
			if c.mentions(text) {
				value(AppHKLM, anchor, name, ResidualFirewallRule, Certain)
			}
		}
	}
	if anchor := c.anchor("tracing_keys"); anchor != "" && c.matchable() {
		for _, name := range r.Subkeys("HKLM", anchor) {
			stem := name
			if i := strings.LastIndexByte(stem, '_'); i > 0 {
				stem = stem[:i]
			}
			if c.matches(stem) {
				key(AppHKLM, anchor+`\`+name, ResidualRasTrace, Possible)
			}
		}
	}
	if anchor := c.anchor("heap_leak_keys"); anchor != "" && len(c.exes) > 0 {
		for _, name := range r.Subkeys("HKLM", anchor) {
			if slices.ContainsFunc(c.exes, func(exe string) bool { return strings.EqualFold(name, exe) }) {
				key(AppHKLM, anchor+`\`+name, ResidualLeakDiagnostics, Certain)
			}
		}
	}
	if c.install != "" {
		for _, anchor := range c.list("app_compat_keys") {
			for _, root := range []AppRegRoot{AppHKCU, AppHKLM} {
				for name := range r.Values(root.Label(), anchor) {
					if c.mentions(name) {
						value(root, anchor, name, ResidualCompatSetting, Certain)
					}
				}
			}
		}
		for _, route := range []struct {
			anchor string
			root   AppRegRoot
			source ResidualSource
		}{{"installer_folder_keys", AppHKLM, ResidualInstallerFolderEntry}, {"mui_cache_keys", AppHKCU, ResidualProgramNameCache}} {
			if anchor := c.anchor(route.anchor); anchor != "" {
				for name := range r.Values(route.root.Label(), anchor) {
					if c.mentions(name) {
						value(route.root, anchor, name, route.source, Certain)
					}
				}
			}
		}
	}
	if anchor := c.anchor("registered_apps_keys"); anchor != "" && c.matchable() {
		for name, text := range r.Values("HKLM", anchor) {
			if windowsRegisteredAppIsSystemEntry(text, c) {
				continue
			}
			if c.matches(name) || c.matches(text) {
				value(AppHKLM, anchor, name, ResidualDefaultProgramsEntry, Possible)
			}
		}
	}
	out = append(out, scanWindowsResidualCOM(ctx, c, r)...)
	return out
}

func scanWindowsResidualCOM(ctx context.Context, c windowsResidualContext, r windowsResidualReader) []ResidualItem {
	if c.install == "" {
		return nil
	}
	var out []ResidualItem
	guids := make(map[string]bool)
	key := func(root AppRegRoot, path string, source ResidualSource) {
		out = append(out, CertainResidual(ResidualKind{Type: ResidualRegistryKey, Root: root, Path: path}, source))
	}
	validGUID := func(guid string) bool {
		guid = strings.TrimSpace(guid)
		return strings.HasPrefix(guid, "{") && !strings.Contains(guid, "-0000-")
	}
	serverMatches := func(server string) bool {
		path := r.Expand(server)
		return path != "" && !windowsResidualSystemFile(path) && c.mentions(path)
	}
	for _, base := range c.list("com_classes_roots") {
		for _, root := range []AppRegRoot{AppHKLM, AppHKCU} {
			classes := base
			if root == AppHKCU {
				classes = strings.Replace(classes, "SOFTWARE", "Software", 1)
			}
			clsid := classes + `\CLSID`
			for n, guid := range r.Subkeys(root.Label(), clsid) {
				if n >= 8000 || ctx.Err() != nil {
					break
				}
				if !validGUID(guid) {
					continue
				}
				path := clsid + `\` + guid
				server := r.Value(root.Label(), path+`\InprocServer32`, "")
				if server == "" {
					server = r.Value(root.Label(), path+`\LocalServer32`, "")
				}
				if !serverMatches(server) {
					continue
				}
				guids[asciiLower(guid)] = true
				key(root, path, ResidualComClass)
				progid := strings.TrimSpace(r.Value(root.Label(), path+`\ProgID`, ""))
				if len(progid) >= 4 && strings.Contains(progid, ".") && r.KeyExists(root.Label(), classes+`\`+progid) {
					key(root, classes+`\`+progid, ResidualComClass)
				}
			}
			typelib := classes + `\TypeLib`
			for n, guid := range r.Subkeys(root.Label(), typelib) {
				if n >= 4000 || ctx.Err() != nil {
					break
				}
				if !validGUID(guid) {
					continue
				}
				path := typelib + `\` + guid
				for n, version := range r.Subkeys(root.Label(), path) {
					if n >= 8 {
						break
					}
					for _, arch := range []string{"win32", "win64"} {
						if serverMatches(r.Value(root.Label(), path+`\`+version+`\0\`+arch, "")) {
							guids[asciiLower(guid)] = true
							key(root, path, ResidualComClass)
							break
						}
					}
				}
			}
		}
	}
	if len(guids) == 0 {
		return out
	}
	hit := func(text string) bool { return guids[asciiLower(strings.TrimSpace(text))] }
	for _, root := range []AppRegRoot{AppHKLM, AppHKLM32, AppHKCU} {
		for _, parent := range c.list("shell_extension_parents") {
			if root == AppHKCU {
				parent = strings.Replace(parent, "SOFTWARE", "Software", 1)
			}
			for _, name := range r.Subkeys(root.Label(), parent) {
				path := parent + `\` + name
				if hit(name) || hit(r.Value(root.Label(), path, "")) {
					key(root, path, ResidualShellExtension)
				}
			}
		}
		approved := c.anchor("shell_extension_approved_keys")
		if approved == "" {
			continue
		}
		if root == AppHKCU {
			approved = strings.Replace(approved, "SOFTWARE", "Software", 1)
		}
		for name := range r.Values(root.Label(), approved) {
			if hit(name) {
				out = append(out, CertainResidual(ResidualKind{Type: ResidualRegistryValue, Root: root, Path: approved, Name: name}, ResidualShellExtension))
			}
		}
	}
	return out
}

// System and cross-application vendor namespaces under SOFTWARE must never be
// claimed wholesale by an unrelated app solely because one value mentions its
// install path (for example HKCU\Software\AMD\HKIDs recording DX/GPU processes).
var (
	windowsSystemRegNamespaces = []string{
		"wow6432node", "microsoft", "windows", "classes", "policies",
		"clients", "registeredapplications", "odbc", "openssh", "default",
	}
	windowsSharedPlatformRegNamespaces = []string{
		"amd", "ati", "nvidia corporation", "intel", "realtek", "qualcomm",
		"valve", "google", "apple computer, inc.", "mozilla", "mozillaplugins",
	}
)

func windowsResidualBlockedVendorNamespace(name string, c windowsResidualContext) bool {
	lower := asciiLower(strings.TrimSpace(name))
	if slices.Contains(windowsSystemRegNamespaces, lower) {
		return true
	}
	if slices.Contains(windowsSharedPlatformRegNamespaces, lower) {
		return !windowsResidualAppOwnsNamespace(name, c)
	}
	return false
}

func windowsResidualAppOwnsNamespace(name string, c windowsResidualContext) bool {
	norm := windowsResidualName(name)
	if norm == "" {
		return false
	}
	if c.publisher != "" && windowsResidualName(c.publisher) == norm {
		return true
	}
	if c.name == norm {
		return true
	}
	for _, field := range strings.Fields(c.token) {
		if windowsResidualName(field) == norm {
			return true
		}
	}
	for _, seg := range strings.Split(strings.ReplaceAll(c.install, "/", `\`), `\`) {
		if windowsResidualName(seg) == norm {
			return true
		}
	}
	return false
}

func windowsRegistryValuesMention(values map[string]string, c windowsResidualContext) bool {
	for _, text := range values {
		if c.mentions(text) {
			return true
		}
	}
	return false
}

// windowsRegistryKeyHasForeignProgram reports whether any registry value in the
// key references an external executable/system/program path or multiple distinct
// external roots outside c.install, proving the key is shared across programs.
func windowsRegistryKeyHasForeignProgram(values map[string]string, c windowsResidualContext) bool {
	foreignRoots := make(map[string]struct{})
	for _, text := range values {
		for _, path := range extractWindowsAbsolutePaths(text) {
			if c.mentions(path) {
				continue
			}
			if windowsPathLooksLikeProgram(path) {
				return true
			}
			root := windowsPathBucket(path)
			if root != "" {
				foreignRoots[root] = struct{}{}
				if len(foreignRoots) >= 2 {
					return true
				}
			}
		}
	}
	return false
}

func extractWindowsAbsolutePaths(text string) []string {
	if len(text) < 4 {
		return nil
	}
	norm := strings.ReplaceAll(asciiLower(text), "/", `\`)
	var out []string
	for i := 0; i+2 < len(norm); i++ {
		if norm[i+1] != ':' || norm[i+2] != '\\' {
			continue
		}
		drive := norm[i]
		if drive < 'a' || drive > 'z' {
			continue
		}
		if i > 0 && isASCIIWord(norm[i-1]) {
			continue
		}
		end := i + 3
		for end < len(norm) {
			ch := norm[end]
			if ch < 0x20 || ch == '"' || ch == '\'' || ch == ';' || ch == '|' || ch == '*' || ch == '<' || ch == '>' || ch == '?' || ch == ',' || ch == '=' {
				break
			}
			end++
		}
		candidate := strings.TrimSpace(norm[i:end])
		if len(candidate) > 3 {
			out = append(out, candidate)
		}
		i = end
	}
	return out
}

func windowsPathLooksLikeProgram(path string) bool {
	for _, prefix := range []string{`\windows\`, `\program files\`, `\program files (x86)\`, `\windowsapps\`, `\appdata\local\programs\`} {
		if strings.Contains(path, prefix) {
			return true
		}
	}
	for _, ext := range []string{".exe", ".dll", ".sys", ".msi", ".bat", ".cmd", ".ps1"} {
		for offset := 0; offset <= len(path)-len(ext); {
			idx := strings.Index(path[offset:], ext)
			if idx < 0 {
				break
			}
			end := offset + idx + len(ext)
			if end == len(path) || !isASCIIWord(path[end]) {
				return true
			}
			offset = end
		}
	}
	return false
}

func windowsPathBucket(path string) string {
	parts := strings.Split(strings.TrimRight(path, `\`), `\`)
	if len(parts) < 2 {
		return ""
	}
	if len(parts) >= 3 {
		return parts[0] + `\` + parts[1] + `\` + parts[2]
	}
	return parts[0] + `\` + parts[1]
}

func windowsEnvListOwned(expanded, install string) bool {
	if install == "" {
		return false
	}
	owned := false
	install = path.Clean(strings.ReplaceAll(install, "\\", "/"))
	for _, segment := range strings.Split(expanded, ";") {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		segment = path.Clean(strings.ReplaceAll(cleaner.Norm(strings.Trim(segment, "\"")), "\\", "/"))
		if segment != install && !strings.HasPrefix(segment, install+"/") {
			return false
		}
		owned = true
	}
	return owned
}

func windowsRegisteredAppIsSystemEntry(capabilitiesPath string, c windowsResidualContext) bool {
	norm := strings.ReplaceAll(asciiLower(strings.TrimSpace(capabilitiesPath)), "/", `\`)
	if strings.HasPrefix(norm, `software\microsoft\`) || strings.HasPrefix(norm, `software\windows\`) {
		return !windowsResidualAppOwnsNamespace("microsoft", c)
	}
	return false
}
