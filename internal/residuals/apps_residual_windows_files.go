package residuals

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func scanWindowsResidualFiles(ctx context.Context, app InstalledApp, c windowsResidualContext, r windowsResidualReader, roots windowsResidualRoots) []ResidualItem {
	var out []ResidualItem
	push := func(path string, source ResidualSource, confidence Confidence, directory bool) {
		if ctx.Err() != nil {
			return
		}
		if item, ok := windowsResidualFile(ctx, path, source, confidence, directory); ok {
			out = append(out, item)
		}
	}
	if app.Discovery != nil {
		for _, path := range app.Discovery.ProgramPaths {
			push(path, ResidualInstallDir, Certain, false)
		}
		for _, path := range app.Discovery.Shortcuts {
			if md, err := os.Stat(path); err == nil && md.Mode().IsRegular() && r.ShortcutTargets(path, app.Discovery.Executable) {
				push(path, ResidualShortcut, Certain, false)
			}
		}
	} else if app.IsAppxPackage() {
		// MSIX package roots under WindowsApps are OS-managed (TrustedInstaller)
		// and must never be proposed for direct residual deletion. Capture only
		// the per-user sandbox data directory so verification sees if any remains.
		if app.PackageFamilyName != "" && roots.local != "" {
			packagesRoot := filepath.Join(roots.local, "Packages")
			pkgData := filepath.Join(packagesRoot, app.PackageFamilyName)
			if confined, err := rules.ConfinedRulePath(packagesRoot, pkgData); err == nil && confined {
				push(pkgData, ResidualAppDataDir, Certain, true)
			}
		}
		// Some Store apps use a display name that differs from their package name
		// (for example DisplayName "ChatGPT" with package "OpenAI.Codex") and also
		// write non-sandboxed data under %APPDATA%/%LOCALAPPDATA%. Surface exact
		// package-name segments as Possible only so shared CLI/companion data is
		// never preselected automatically.
		if vendor, product := storeAppPackageNameHints(app.RegistrySubpath, c.list("generic_folder_names")); product != "" {
			for _, root := range roots.data {
				candidates := []string{filepath.Join(root, product)}
				if vendor != "" {
					candidates = append(candidates, filepath.Join(root, vendor, product))
				}
				for _, path := range candidates {
					md, err := os.Lstat(path)
					confined, confErr := rules.ConfinedRulePath(root, path)
					if err == nil && md.IsDir() && !cleaner.IsLink(md) && confined && confErr == nil {
						push(path, ResidualLikelyAppDataDir, Possible, true)
					}
				}
			}
		}
	} else if app.InstallLocation != nil {
		installConfidence := Certain
		if c.suiteFamilyInstalled {
			// Registered family products can still own files inside the tree;
			// deleting it would orphan them into broken installations.
			installConfidence = Possible
		}
		push(*app.InstallLocation, ResidualInstallDir, installConfidence, false)
		for p := filepath.Dir(*app.InstallLocation); p != filepath.Dir(p); p = filepath.Dir(p) {
			if ctx.Err() != nil || cleaner.IsProtectedResidualPath(p) {
				break
			}
			if _, err := os.Stat(p); err == nil {
				hasFile := false
				_ = filepath.WalkDir(p, func(_ string, e fs.DirEntry, err error) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if err == nil && e.Type().IsRegular() {
						hasFile = true
						return fs.SkipAll
					}
					return nil
				})
				if hasFile {
					break
				}
				push(p, ResidualEmptyInstallParent, Certain, true)
			}
		}
	}
	if definition := c.snapshot.Definition("residual-windows"); definition != nil {
		for _, alias := range definition.AppDataAliases {
			if !AppRegistrationMatches(app, alias.RegistryID, alias.Name, alias.Publisher) {
				continue
			}
			for _, root := range roots.data {
				path := filepath.Join(root, alias.Directory)
				md, err := os.Lstat(path)
				confined, confErr := rules.ConfinedRulePath(root, path)
				if err == nil && md.IsDir() && !cleaner.IsLink(md) && confined && confErr == nil {
					push(path, ResidualAppDataDir, Possible, true)
				}
			}
		}
	}
	if c.matchable() {
		for _, root := range roots.data {
			push(filepath.Join(root, c.token), ResidualAppDataDir, Certain, true)
			if c.shortToken != "" {
				// The display name carried a version; the folder usually drops it.
				// A version-stripped family directory is shared across product
				// generations (Program Files\Microsoft Visual Studio holds 2022
				// even when scanning 2012), so generation-marked children decide:
				// matching children are this version's data, other generations
				// prove the parent is shared and must not be claimed.
				pushFamilyDirectory(ctx, filepath.Join(root, c.shortToken), c.generations, ResidualAppDataDir, Certain, push)
			}
			if IsSafeAppToken(c.publisher) {
				push(filepath.Join(root, c.publisher, c.token), ResidualAppDataDir, Certain, true)
			}
			for _, entry := range windowsResidualEntries(root, 4000) {
				if entry.IsDir() && !strings.EqualFold(entry.Name(), c.token) && c.matches(entry.Name()) {
					pushFamilyDirectory(ctx, filepath.Join(root, entry.Name()), c.generations, ResidualLikelyAppDataDir, Possible, push)
				}
			}
		}
		seen := make(map[string]bool)
		for _, root := range roots.shortcuts {
			if seen[cleaner.Norm(root)] {
				continue
			}
			seen[cleaner.Norm(root)] = true
			windowsResidualWalk(ctx, root, 4, 4000, func(path string, entry fs.DirEntry) {
				stem := strings.TrimSuffix(entry.Name(), ".lnk")
				if !c.matches(stem) {
					return
				}
				confidence := Possible
				if windowsResidualName(stem) == c.name {
					confidence = Certain
				}
				if entry.IsDir() {
					push(path, ResidualStartMenuDir, confidence, true)
				} else if strings.HasSuffix(asciiLower(entry.Name()), ".lnk") {
					push(path, ResidualShortcut, confidence, false)
				}
			})
		}
	}
	if c.install != "" || len(c.exes) > 0 {
		tasks := filepath.Join(roots.system, "System32", "Tasks")
		windowsResidualWalk(ctx, tasks, 6, 3999, func(path string, entry fs.DirEntry) {
			if !entry.Type().IsRegular() {
				return
			}
			rel, err := filepath.Rel(tasks, path)
			if err != nil {
				return
			}
			rel = strings.ReplaceAll(rel, string(filepath.Separator), `\`)
			if strings.HasPrefix(asciiLower(rel), `microsoft\windows\`) {
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return
			}
			text := windowsResidualTaskText(data)
			hitDir, hitExe := c.mentions(text), c.mentionsExe(text)
			if !hitDir && (!hitExe || windowsResidualSystemFile(asciiLower(text))) {
				return
			}
			confidence := Possible
			if hitDir {
				confidence = Certain
			}
			out = append(out, NewResidualItem(ResidualKind{Type: ResidualScheduledTask, Path: `\` + rel}, ResidualTaskSource, confidence))
		})
	}
	if len(c.exes) > 0 {
		prefetch := filepath.Join(roots.system, "Prefetch")
		for _, entry := range windowsResidualEntries(prefetch, -1) {
			exe := platform.WindowsResidualPrefetchExecutable(entry.Name())
			if exe != "" && slices.Contains(c.exes, exe) {
				push(filepath.Join(prefetch, entry.Name()), ResidualPrefetchFile, Certain, false)
			}
		}
		if roots.local != "" {
			dumps := filepath.Join(roots.local, "CrashDumps")
			for _, entry := range windowsResidualEntries(dumps, -1) {
				name := asciiLower(entry.Name())
				if strings.HasSuffix(name, ".dmp") && slices.ContainsFunc(c.exes, func(exe string) bool { return strings.HasPrefix(name, exe) }) {
					push(filepath.Join(dumps, entry.Name()), ResidualCrashDump, Certain, false)
				}
			}
		}
	}
	command := app.QuietUninstallString
	if command == nil {
		command = app.UninstallString
	}
	if command != nil && !strings.Contains(asciiLower(*command), "msiexec") {
		exe, _ := SplitCommand(*command)
		name := asciiLower(filepath.Base(exe))
		parent := filepath.Dir(exe)
		if exe != "" && parent != "." && cleaner.Norm(parent) != c.install && (strings.HasPrefix(name, "unins") || strings.Contains(name, "uninstall") || strings.Contains(name, "uninst")) {
			if c.install != "" && cleaner.AtOrUnder(cleaner.Norm(parent), c.install) && !cleaner.IsProtectedResidualPath(parent) {
				conf := Certain
				if c.suiteFamilyInstalled {
					conf = Possible
				}
				push(parent, ResidualUninstallerLeftover, conf, true)
			} else {
				push(exe, ResidualUninstallerLeftover, Possible, false)
			}
		}
	}
	return out
}

func windowsResidualSystemFile(path string) bool {
	return strings.Contains(path, `\windows\system32\`) ||
		strings.Contains(path, `\windows\syswow64\`) ||
		strings.Contains(path, `\windows\winsxs\`) ||
		strings.Contains(path, `\windows\servicing\`) ||
		strings.Contains(path, `%systemroot%\`) ||
		strings.Contains(path, `%windir%\`) ||
		strings.Contains(path, `\systemroot\`)
}

// pushFamilyDirectory decides what a version-stripped family directory proves.
// Generation-marked children (dotted numbers like 11.0 or years like 2022) are
// version evidence: matching generations are this version's data, and any
// generation child proves the parent itself is shared and never residual.
func pushFamilyDirectory(ctx context.Context, dir string, generations []string, source ResidualSource, confidence Confidence, push func(string, ResidualSource, Confidence, bool)) {
	if ctx.Err() != nil {
		return
	}
	entries := windowsResidualEntries(dir, 300)
	markers := 0
	var owned []string
	for _, entry := range entries {
		if !entry.IsDir() || !windowsResidualGenerationMarker(entry.Name()) {
			continue
		}
		markers++
		if slices.ContainsFunc(generations, func(g string) bool { return strings.EqualFold(entry.Name(), g) }) {
			owned = append(owned, filepath.Join(dir, entry.Name()))
		}
	}
	if markers == 0 {
		push(dir, source, confidence, true)
		return
	}
	for _, child := range owned {
		push(child, source, confidence, true)
	}
}

func storeAppPackageNameHints(packageFullName string, generic []string) (vendor, product string) {
	pkgName, _, _ := strings.Cut(packageFullName, "_")
	rawParts := strings.Split(pkgName, ".")
	parts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		part = strings.TrimSpace(part)
		if part != "" {
			parts = append(parts, part)
		}
	}
	isNoise := func(s string) bool {
		switch asciiLower(s) {
		case "windows", "desktop", "app", "store", "client", "main", "com", "org", "net", "io", "dev", "sdk", "runtime":
			return true
		}
		return false
	}
	for len(parts) > 0 && isNoise(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	validSegment := func(s string) bool {
		if s == "" || strings.ContainsAny(s, `\/:`) || !IsSafeAppToken(s) {
			return false
		}
		// Reject opaque Store publisher/product IDs that start with digits or are hex hashes.
		if s[0] >= '0' && s[0] <= '9' {
			return false
		}
		if windowsResidualToken(s) != s {
			return false
		}
		if slices.Contains(generic, windowsResidualName(s)) {
			return false
		}
		return !isNoise(s)
	}
	if len(parts) == 0 {
		return "", ""
	}
	candProduct := parts[len(parts)-1]
	if !validSegment(candProduct) {
		return "", ""
	}
	candVendor := ""
	if len(parts) >= 2 && validSegment(parts[len(parts)-2]) && !strings.EqualFold(parts[len(parts)-2], candProduct) {
		candVendor = parts[len(parts)-2]
	}
	return candVendor, candProduct
}
