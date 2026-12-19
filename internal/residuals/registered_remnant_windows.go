package residuals

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// A missing launcher on its own is also consistent with a broken install.
// Require a direct vendor uninstall executable and independent icon evidence.
func remnantDirectory(a InstalledApp) string {
	if a.IsSystemComponent || a.Suite != nil || a.Discovery != nil || (a.RegistryRoot != AppHKLM && a.RegistryRoot != AppHKLM32 && a.RegistryRoot != AppHKCU) || a.UninstallString == nil || a.DisplayIcon == nil || a.Name == "" {
		return ""
	}
	if !strings.EqualFold(filepath.Dir(a.RegistrySubpath), "Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall") {
		return ""
	}
	exe, _ := SplitCommand(*a.UninstallString)
	name := strings.ToLower(filepath.Base(exe))
	if !filepath.IsAbs(exe) || filepath.Clean(exe) != exe || !strings.HasPrefix(name, "unins") || !strings.HasSuffix(name, ".exe") {
		return ""
	}
	if a.QuietUninstallString != nil {
		quiet, _ := SplitCommand(*a.QuietUninstallString)
		if !strings.EqualFold(quiet, exe) {
			return ""
		}
	}
	dir := filepath.Dir(exe)
	if cleaner.IsProtectedResidualPath(dir) || cleaner.HasWhitelistEntryUnder(dir) {
		return ""
	}
	if a.InstallLocation != nil && !strings.EqualFold(filepath.Clean(*a.InstallLocation), dir) {
		return ""
	}
	icon, ok := DisplayIconPath(*a.DisplayIcon)
	if !ok || !strings.EqualFold(filepath.Dir(icon), dir) || strings.EqualFold(icon, exe) {
		return ""
	}
	if !strings.EqualFold(filepath.Ext(icon), ".exe") {
		product, named := strings.CutPrefix(strings.TrimSuffix(name, ".exe"), "uninstall ")
		display := strings.ToLower(a.Name)
		if !named || product == "" || !strings.EqualFold(filepath.Base(icon), "uninstallerIcon.ico") ||
			(display != product && !strings.HasPrefix(display, product+" ")) {
			return ""
		}
	}
	if _, err := os.Lstat(exe); !os.IsNotExist(err) {
		return ""
	}
	return dir
}

// Do not infer absence from a failed stat, a missing DisplayIcon, or an
// incomplete walk. Unrecognized files, user data and junctions veto recovery.
func onlyLibraryRemnants(ctx context.Context, dir string) bool {
	md, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return ctx.Err() == nil
	}
	if err != nil || !md.IsDir() || cleaner.IsLink(md) {
		return false
	}
	id, ok := platform.ObjectID(dir)
	if !ok {
		return false
	}
	count := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		count++
		if count > 4096 || cleaner.IsProtectedResidualPath(path) {
			return fs.ErrInvalid
		}
		info, err := d.Info()
		if err != nil || cleaner.IsLink(info) {
			return fs.ErrInvalid
		}
		if !info.IsDir() && (!info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".dll")) {
			return fs.ErrInvalid
		}
		return nil
	})
	after, ok := platform.ObjectID(dir)
	return err == nil && ctx.Err() == nil && ok && after == id
}

func remnantRegistrationReady(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Lstat(dir)
	return os.IsNotExist(err)
}

func registeredPayloadGone(a InstalledApp) bool {
	dir := remnantDirectory(a)
	return dir != "" && platform.DirectProgramDirectory(dir, a.RegistryRoot == AppHKCU) && onlyLibraryRemnants(context.Background(), dir)
}

func sameRecord(a, b InstalledApp) bool {
	same := func(x, y *string) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.RegistryRoot == b.RegistryRoot && strings.EqualFold(a.RegistrySubpath, b.RegistrySubpath) && a.Name == b.Name && a.Version == b.Version && a.Publisher == b.Publisher && same(a.UninstallString, b.UninstallString) && same(a.QuietUninstallString, b.QuietUninstallString) && same(a.DisplayIcon, b.DisplayIcon)
}

func liveRemnantDirectory(ctx context.Context, a InstalledApp) string {
	dir := remnantDirectory(a)
	if dir == "" || !platform.DirectProgramDirectory(dir, a.RegistryRoot == AppHKCU) || !onlyLibraryRemnants(ctx, dir) {
		return ""
	}
	if platform.HasRelatedAppProcess(cleaner.Norm(dir), appCommandStem(*a.UninstallString)) {
		return ""
	}
	for _, record := range platform.ReadWindowsAppRegistrations(ctx) {
		current := appFromRecord(record)
		if sameRecord(a, current) && strings.EqualFold(remnantDirectory(current), dir) && ctx.Err() == nil {
			return dir
		}
	}
	return ""
}

// ReviewRegisteredRemnants narrows the pre-uninstall snapshot. The surviving
// registration never authorizes broad vendor, data, service or task matches.
func ReviewRegisteredRemnants(ctx context.Context, a InstalledApp, items []ResidualItem) ([]ResidualItem, bool) {
	dir := liveRemnantDirectory(ctx, a)
	if dir == "" {
		return nil, false
	}
	return reviewedRemnants(a, dir, items)
}

func reviewedRemnants(a InstalledApp, dir string, items []ResidualItem) ([]ResidualItem, bool) {
	var folder, key *ResidualItem
	for _, item := range items {
		k := item.Kind
		item.RequiresConfirmation = true
		item.registeredOwner = &a
		switch {
		case item.Source == ResidualInstallDir && k.Type == ResidualDirectory && strings.EqualFold(k.Path, dir):
			if item.Identity == nil || !item.Identity.HasStable() || !item.Identity.Recheck(dir) {
				return nil, false
			}
			folder = &item
		case item.Source == ResidualUninstallEntry && k.Type == ResidualRegistryKey && k.Root == a.RegistryRoot && strings.EqualFold(k.Path, a.RegistrySubpath):
			key = &item
		}
	}
	if key == nil {
		return nil, false
	}
	if folder != nil {
		return []ResidualItem{*folder, *key}, true
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return nil, false
	}
	return []ResidualItem{*key}, true
}

func RegisteredRemnantsAllowed(ctx context.Context, a InstalledApp, items []ResidualItem) bool {
	dir := liveRemnantDirectory(ctx, a)
	return registeredSelectionMatches(a, dir, items)
}

func registeredSelectionMatches(a InstalledApp, dir string, items []ResidualItem) bool {
	if dir == "" || len(items) == 0 {
		return false
	}
	for _, item := range items {
		if item.registeredOwner == nil || !sameRecord(a, *item.registeredOwner) {
			return false
		}
		k := item.Kind
		switch item.Source {
		case ResidualInstallDir:
			if k.Type != ResidualDirectory || !strings.EqualFold(k.Path, dir) || item.Identity == nil || !item.Identity.HasStable() || !item.Identity.Recheck(dir) {
				return false
			}
		case ResidualUninstallEntry:
			if k.Type != ResidualRegistryKey || k.Root != a.RegistryRoot || !strings.EqualFold(k.Path, a.RegistrySubpath) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
