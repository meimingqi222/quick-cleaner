package cleaner

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// IsVirtualPath reports whether path identifies an opaque non-filesystem target.
func IsVirtualPath(path string) bool {
	return strings.HasPrefix(path, "tmutil://snapshot/") || strings.HasPrefix(path, "docker://image/") || path == "brew://cleanup"
}

// WindowsSystemDir returns the normalized SystemRoot path used by safety policy.
func WindowsSystemDir() string { return defaultPolicy().windows }

// Norm is the shared lexical comparison form; it deliberately does not resolve dots or links.
func Norm(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '/':
			b.WriteByte('\\')
		case 'İ':
			b.WriteString("i\u0307")
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return strings.TrimRight(b.String(), `\`)
}

// AtOrUnder reports whether s is base or a descendant in Norm form.
func AtOrUnder(s, base string) bool { return atOrUnder(s, base) }

func atOrUnder(s, base string) bool {
	return strings.HasPrefix(s, base) && (len(s) == len(base) || s[len(base)] == '\\')
}
func member(s string, list []string) bool {
	for _, v := range list {
		if s == v {
			return true
		}
	}
	return false
}
func beneath(s string, list []string) bool {
	for _, v := range list {
		if atOrUnder(s, v) {
			return true
		}
	}
	return false
}

var driveExact = []string{
	`\program files`, `\program files (x86)`, `\programdata`, `\users`,
	`\program files\common files`, `\program files (x86)\common files`, `\program files\modifiablewindowsapps`,
	`\programdata\microsoft`, `\programdata\package cache`,
	`\programdata\microsoft\windows`, `\programdata\microsoft\windows\start menu`,
	`\programdata\microsoft\windows\start menu\programs`, `\programdata\microsoft\windows\start menu\programs\startup`,
}
var windowsBuiltInProgramDirs = []string{
	`\program files\windowsapps`,
	`\program files\windows defender`, `\program files\windows defender advanced threat protection`,
	`\program files\windows mail`, `\program files\windows media player`, `\program files\windows nt`,
	`\program files\windows photo viewer`, `\program files\windows security`, `\program files\windowspowershell`,
	`\program files\internet explorer`, `\program files\reference assemblies`,
	`\program files (x86)\windows defender`, `\program files (x86)\windows mail`,
	`\program files (x86)\windows media player`, `\program files (x86)\windows nt`,
	`\program files (x86)\windows photo viewer`, `\program files (x86)\windowspowershell`,
	`\program files (x86)\internet explorer`, `\program files (x86)\reference assemblies`,
}
var macPrefixes = []string{`\system`, `\library`, `\applications`, `\bin`, `\sbin`, `\usr`, `\private\etc`, `\private\var\db`, `\private\var\root`, `\private\var\vm`, `\private\var\protected`}
var macMountedRoles = []string{"recovery", "preboot", "update", "vm"}
var homeExact = []string{"", `\desktop`, `\documents`, `\downloads`, `\pictures`, `\videos`, `\music`}
var profileExact = []string{
	`\appdata`, `\appdata\local`, `\appdata\locallow`, `\appdata\roaming`,
	`\appdata\local\programs`, `\appdata\local\packages`, `\appdata\local\microsoft`,
	`\appdata\roaming\microsoft`, `\appdata\roaming\microsoft\windows`,
	`\appdata\roaming\microsoft\windows\start menu`, `\appdata\roaming\microsoft\windows\start menu\programs`,
	`\appdata\roaming\microsoft\windows\start menu\programs\startup`,
}

// safetyPolicy captures platform facts once, independently of the host running path-policy tests.
type safetyPolicy struct {
	goos, windows, home, processHome, public string
	known                                    []string
}

func newSafetyPolicy(goos, windows, home, processHome, public string, known []string) safetyPolicy {
	p := safetyPolicy{goos: goos, windows: Norm(windows), home: Norm(home), processHome: Norm(processHome), public: Norm(public)}
	for _, k := range known {
		p.known = append(p.known, Norm(k))
	}
	return p
}

var policyOnce sync.Once
var policy safetyPolicy

func defaultPolicy() safetyPolicy {
	policyOnce.Do(func() {
		home, _ := platform.UserHome()
		windows := platform.SystemWindowsDirectory()
		if windows == "" {
			windows = `C:\Windows`
		}
		processHome := ""
		public := ""
		var known []string
		if runtime.GOOS == "windows" {
			processHome = home
			public = os.Getenv("PUBLIC")
			known = platform.KnownFolders()
		}
		// Linux is a migration-test host, not a supported cleaner product platform.
		policy = newSafetyPolicy(runtime.GOOS, windows, home, processHome, public, known)
	})
	return policy
}
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func macMountedHelperVolume(n string) bool {
	rest, ok := strings.CutPrefix(n, `\volumes\`)
	if !ok || rest == "" {
		return false
	}
	name, _, _ := strings.Cut(rest, `\`)
	return member(name, macMountedRoles)
}
func IsNTFSMetaName(name string) bool { return platform.IsNTFSMetaName(name) }
func (p safetyPolicy) systemRoot(path string) bool {
	n := Norm(path)
	return len(n) <= 3 || (p.goos == "darwin" && beneath(n, macPrefixes)) || n == p.windows || (len(n) >= 2 && member(n[2:], driveExact))
}

// systemManagedLocation marks install- and servicing-owned Windows locations
// that arbitrary file deletion must not treat as ordinary large files. They are
// not part of IsProtected because owner-aware flows (for example uninstall or
// package-manager channels) make their own narrower decisions.
func (p safetyPolicy) systemManagedLocation(path string) bool {
	if p.goos != "windows" {
		return false
	}
	n := Norm(path)
	if len(n) >= 2 && beneath(n[2:], []string{`\program files`, `\program files (x86)`}) {
		return true
	}
	if p.windows != "" && atOrUnder(n, p.windows) {
		rest := n[len(p.windows):]
		return beneath(rest, []string{`\installer`, `\softwaredistribution`})
	}
	return false
}

func IsSystemManagedLocation(path string) bool { return defaultPolicy().systemManagedLocation(path) }

func IsSystemRootDir(path string) bool         { return defaultPolicy().systemRoot(path) }
func IsProtectedResidualPath(path string) bool { return IsSystemRootDir(path) || IsProtected(path) }
func IsProtected(path string) bool             { return defaultPolicy().protected(path, false) }
func IsContentsProtected(path string) bool     { return defaultPolicy().protected(path, true) }
func (p safetyPolicy) protected(path string, contents bool) bool {
	if IsManagedAgentWorktree(path) {
		return true
	}
	n := Norm(path)
	if len(n) <= 3 || IsWhitelisted(path) {
		return true
	}
	if p.goos == "darwin" && (beneath(n, macPrefixes) || macMountedHelperVolume(n) || (p.home != "" && member(n, []string{p.home, p.home + `\library`, p.home + `\library\application support`}))) {
		return true
	}
	if IsNTFSMetaName(n[strings.LastIndex(n, `\`)+1:]) {
		return true
	}
	if p.goos == "windows" && !contents && p.home != "" && n == p.home+"\\appdata\\local\\temp" {
		return true
	}
	if atOrUnder(n, p.windows) {
		rest := n[len(p.windows):]
		// Only the Windows cleanup rule roots may be emptied.
		allowed := false
		for _, root := range []string{"\\temp", "\\systemtemp", "\\logs", "\\softwaredistribution\\download"} {
			if atOrUnder(rest, root) {
				allowed = contents || rest != root
				break
			}
		}
		if !allowed {
			return true
		}
	}
	if len(n) >= 2 && (member(n[2:], driveExact) || beneath(n[2:], []string{`\system volume information`, `\$windows.~bt`, `\recovery`}) || (p.goos == "windows" && beneath(n[2:], windowsBuiltInProgramDirs))) {
		return true
	}
	for _, h := range []string{p.home, p.processHome} {
		if h != "" && atOrUnder(n, h) && member(n[len(h):], homeExact) {
			return true
		}
	}
	if p.public != "" && atOrUnder(n, p.public) && (member(n[len(p.public):], homeExact) || n == p.public+`\libraries`) {
		return true
	}
	if member(n, p.known) {
		return true
	}
	for _, suffix := range profileExact {
		if strings.HasSuffix(n, suffix) {
			root := strings.TrimSuffix(n, suffix)
			if len(root) >= 2 && strings.HasPrefix(root[2:], `\users\`) {
				name := root[9:]
				if name != "" && !strings.Contains(name, `\`) {
					return true
				}
			}
		}
	}
	return false
}
func IsDevelopmentInstallationPath(path string) bool {
	return developmentInstallationPath(path, os.Stat)
}

// developmentInstallationPath is the install-ownership check. stat is os.Stat
// for callers, or a scan-local cache: one discovery walk otherwise stats the
// same ancestor files once per candidate.
func developmentInstallationPath(path string, stat func(string) (os.FileInfo, error)) bool {
	return developmentInstallationLexical(path) || developmentInstallationAncestors(path, stat)
}

// DevelopmentInstallationLexical checks lexical path markers indicating a tool-managed installation.
func DevelopmentInstallationLexical(path string) bool {
	return developmentInstallationLexical(path)
}

func developmentInstallationLexical(path string) bool {
	n := strings.ReplaceAll(Norm(path), `\`, "/") + "/"
	for _, part := range strings.Split(n, "/") {
		if strings.HasSuffix(part, ".app") || part == "appdata" {
			return true
		}
	}
	for _, prefix := range []string{"/library/application support/", "/library/extensions/", "/.nvm/", "/.fnm/", "/.volta/", "/.asdf/installs/", "/mise/installs/", "/.pyenv/versions/", "/.bun/install/", "/.local/share/uv/tools/", "/.local/share/pipx/", "/.local/pipx/", "/.conda/envs/", "/miniconda3/", "/anaconda3/", "/miniforge3/", "/.workbuddy/binaries/", "/lib/node_modules", "/pnpm/global/", "/.npm-global/"} {
		if strings.Contains(n, prefix) {
			return true
		}
	}
	for a := filepath.Dir(path); a != path; path, a = a, filepath.Dir(a) {
		if strings.EqualFold(filepath.Base(a), "node_modules") {
			return true
		}
	}
	return false
}

// DevelopmentInstallationAncestors checks ancestor environment markers indicating an installation.
func DevelopmentInstallationAncestors(path string, stat func(string) (os.FileInfo, error)) bool {
	return developmentInstallationAncestors(path, stat)
}

func developmentInstallationAncestors(path string, stat func(string) (os.FileInfo, error)) bool {
	for a := filepath.Dir(path); a != path; path, a = a, filepath.Dir(a) {
		for _, m := range []string{"conda-meta", "pipx_metadata.json", "pyvenv.cfg"} {
			info, err := stat(filepath.Join(a, m))
			if err == nil && ((m == "conda-meta" && info.IsDir()) || (m != "conda-meta" && info.Mode().IsRegular())) {
				return true
			}
		}
	}
	return false
}
func IsManagedAgentWorktree(path string) bool {
	for {
		if strings.EqualFold(filepath.Base(path), "subagent-worktrees") {
			parent := filepath.Dir(path)
			if parent == path {
				return true
			}
			for _, m := range []string{".maka-storage-root.json", ".maka-host-composition.json", "runtime.sqlite"} {
				if _, err := os.Lstat(filepath.Join(parent, m)); !os.IsNotExist(err) {
					return true
				}
			}
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

var elevatedParents = []string{`\library\application support`, `\library\application scripts`, `\library\caches`, `\library\logs`, `\library\preferences`, `\library\launchagents`, `\library\launchdaemons`, `\library\privilegedhelpertools`, `\private\var\db\receipts`}

func (p safetyPolicy) elevated(path string) bool {
	if p.goos != "darwin" {
		return false
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	// The macOS lexical grammar is used even on the migration test host.
	s := strings.TrimRight(path, "/")
	i := strings.LastIndex(s, "/")
	if i < 0 {
		return false
	}
	name := asciiLower(s[i+1:])
	if name == "com.apple" || strings.HasPrefix(name, "com.apple.") || member(name, []string{"systemconfiguration", "crashreporter", "keychains", "security", "preferencepanes", "systemprofiler", "logs", "caches", "managedpreferences", "systemmigration", "apple"}) {
		return false
	}
	return member(Norm(s[:i]), elevatedParents)
}
func IsElevatedResidualTarget(path string) bool { return defaultPolicy().elevated(path) }
func (p safetyPolicy) underAppSupport(path string) bool {
	root := p.home + `\library\application support`
	n := Norm(path)
	return p.goos == "darwin" && p.home != "" && n != root && atOrUnder(n, root)
}
func UnderHomeAppSupport(path string) bool { return defaultPolicy().underAppSupport(path) }

// A denial on a file never grants authority to change its parent or other
// links to the same object. Limit ACL repair to disposable user data.
func (p safetyPolicy) repairable(path string) bool {
	n := Norm(path)
	if p.goos != "windows" || p.home == "" || !atOrUnder(n, p.home) || p.protected(path, false) || atOrUnder(n, p.windows) || p.systemManagedLocation(path) {
		return false
	}
	if !atOrUnder(n, p.home+"\\appdata") && !strings.HasPrefix(n, p.home+"\\.") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(n[len(p.home):], "\\"), "\\")
	for _, part := range parts[:len(parts)-1] {
		switch part {
		case "temp", "cache", "caches", "logs", "code cache", "gpucache":
			return true
		}
	}
	return false
}

func repairDeleteAccess(path string) bool {
	if !defaultPolicy().repairable(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for cur := path; ; cur = filepath.Dir(cur) {
		md, err := os.Lstat(cur)
		if err != nil || IsLink(md) {
			return false
		}
		if cur == path && !md.IsDir() {
			if links, _, known := platform.DevEnvStorageFileInfo(path); !known || links != 1 {
				return false
			}
		}
		if filepath.Dir(cur) == cur {
			break
		}
	}
	return platform.ForceDeleteAccess(path)
}

func (p *CleanProgress) updateCacheBlocked(path string) bool {
	if runtime.GOOS != "windows" || !atOrUnder(Norm(path), WindowsSystemDir()+"\\softwaredistribution\\download") {
		return false
	}
	return !p.updateAvailable(platform.UpdateCacheIdle)
}

func (p *CleanProgress) updateAvailable(query func() bool) bool {
	p.updateOnce.Do(func() { p.updateIdle = query() })
	return p.updateIdle
}

// A lexical policy cannot authorize a target reached through an ancestor
// junction. The final link itself can still be unlinked without traversal.
func (p *CleanProgress) safeParents(path string, contents bool) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	if !filepath.IsAbs(path) || Norm(filepath.Clean(path)) != Norm(path) || strings.HasPrefix(path, "\\\\") {
		return false
	}
	// TEMP commonly includes an 8.3 user name. Check its expanded location
	// against the same policy, including exclusions beneath a selected tree.
	for _, part := range strings.Split(Norm(path), "\\") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	if strings.Contains(path, "~") {
		full, ok := platform.LongCleanupPath(path)
		if !ok {
			return false
		}
		if Norm(full) != Norm(path) && (defaultPolicy().protected(full, contents) || HasWhitelistEntryUnder(full) || p.updateCacheBlocked(full)) {
			return false
		}
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		md, err := os.Lstat(dir)
		if err != nil || IsLink(md) {
			return false
		}
		if filepath.Dir(dir) == dir {
			return true
		}
	}
}

func (p safetyPolicy) contentsCutoff(dir string, now time.Time) int64 {
	if p.goos != "windows" {
		return 0
	}
	n := Norm(dir)
	switch {
	case atOrUnder(n, p.windows+"\\softwaredistribution\\download"):
		return now.Add(-7 * 24 * time.Hour).Unix()
	case n == p.windows+"\\temp", n == p.windows+"\\systemtemp", p.home != "" && n == p.home+"\\appdata\\local\\temp":
		return now.Add(-24 * time.Hour).Unix()
	}
	return 0
}
