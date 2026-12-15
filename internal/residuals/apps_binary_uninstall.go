package residuals

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

const elevatedBinaryUninstallScript = `on run argv
    set userHome to item 1 of argv as text
    set binaryPath to item 2 of argv as text
    set cmd to "/usr/bin/env -i PATH=/usr/bin:/bin:/usr/sbin:/sbin HOME=" & quoted form of userHome & " " & quoted form of binaryPath
    repeat with i from 3 to count of argv
        set cmd to cmd & " " & quoted form of (item i of argv as text)
    end repeat
    do shell script cmd with administrator privileges
end run`

// RunReviewedBinaryUninstaller executes a declared, code-signed in-bundle
// official uninstaller binary. Once matched by bundle ID, failures are owned
// here and must never fall back to deleting the application directly.
func RunReviewedBinaryUninstaller(app InstalledApp, trash func(string) error) (handled bool, err error) {
	if app.Discovery != nil || app.IsSystemComponent || app.RegistryRoot != AppHKCU {
		return false, nil
	}
	spec := ReviewedBinaryUninstaller(app.RegistrySubpath)
	if spec == nil {
		return false, nil
	}
	home, ok := platform.UserHome()
	if !ok {
		return true, errors.New("original user home unavailable")
	}
	return true, runReviewedBinaryIn(app, *spec, home, platform.ReadBundleMetadata, verifySignedAppBinary, executeReviewedAppBinary, trash)
}

func runReviewedBinaryIn(
	app InstalledApp,
	spec rules.BinaryUninstaller,
	home string,
	metadata func(string) (*string, *string),
	verify func(bundle, binary, teamID string) error,
	execute func(binary string, spec rules.BinaryUninstaller, home string) error,
	trash func(string) error,
) error {
	if app.InstallLocation == nil {
		return errors.New("application path unavailable")
	}
	location := filepath.Clean(*app.InstallLocation)
	if location == "/System" || strings.HasPrefix(location, "/System/") || filepath.Ext(location) != ".app" || cleaner.IsWhitelisted(location) || cleaner.IsManagedAgentWorktree(location) {
		return fmt.Errorf("application path cannot be verified: %s", location)
	}
	info, err := os.Lstat(location)
	if err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return fmt.Errorf("application path cannot be verified: %s", location)
	}
	// Keep the original directory alive through uninstall so a replacement
	// cannot acquire its inode before the Trash check.
	if spec.TrashBundleAfter {
		dir, err := os.Open(location)
		if err != nil {
			return err
		}
		defer dir.Close()
		pinned, err := dir.Stat()
		if err != nil || !os.SameFile(info, pinned) {
			return fmt.Errorf("application bundle identity changed: %s", location)
		}
	}
	plist := filepath.Join(location, "Contents", "Info.plist")
	if confined, err := rules.ConfinedRuleFile(location, plist); err != nil || !confined {
		return fmt.Errorf("application identity unavailable: %s", location)
	}
	id, _ := metadata(plist)
	if id == nil || *id != spec.BundleID {
		return fmt.Errorf("application bundle identity changed: %s", location)
	}
	binary := filepath.Join(location, filepath.FromSlash(spec.Binary))
	if confined, err := rules.ConfinedRuleFile(location, binary); err != nil || !confined {
		return errors.New("official uninstaller binary unavailable; no fallback deletion performed")
	}
	binInfo, err := os.Lstat(binary)
	if err != nil || !binInfo.Mode().IsRegular() || cleaner.IsLink(binInfo) || binInfo.Mode().Perm()&0o111 == 0 {
		return errors.New("official uninstaller binary unavailable or not executable; no fallback deletion performed")
	}
	if err := verify(location, binary, spec.TeamID); err != nil {
		return fmt.Errorf("official uninstaller signature verification failed: %w", err)
	}
	if err := execute(binary, spec, home); err != nil {
		return err
	}
	if spec.TrashBundleAfter {
		if err := trashRemainingBundle(location, info, trash); err != nil {
			return err
		}
	}
	if !waitForAppBundleRemoval(location) {
		return fmt.Errorf("official uninstaller exited but application still exists or cannot be verified: %s", location)
	}
	return nil
}

func trashRemainingBundle(location string, original os.FileInfo, trash func(string) error) error {
	current, err := os.Lstat(location)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("application state cannot be verified after official uninstall: %w", err)
	}
	if !current.IsDir() || cleaner.IsLink(current) || !os.SameFile(original, current) {
		return errors.New("application bundle was replaced during official uninstall")
	}
	if trash == nil {
		return errors.New("trash action unavailable after official uninstall")
	}
	if err := trash(location); err != nil {
		return fmt.Errorf("official uninstall succeeded but removing application bundle failed: %w", err)
	}
	return nil
}

func verifySignedAppBinary(bundle, binary, expectedTeamID string) error {
	for _, target := range []string{bundle, binary} {
		verify, ok := core.RunWithTimeout("/usr/bin/codesign", []string{"--verify", "--strict", target}, 30*time.Second)
		if !ok || !verify.OK {
			return fmt.Errorf("codesign verify failed for %s", filepath.Base(target))
		}
		detail, ok := core.RunWithTimeout("/usr/bin/codesign", []string{"-d", "--verbose=4", target}, 15*time.Second)
		if !ok || !detail.OK {
			return fmt.Errorf("codesign metadata unavailable for %s", filepath.Base(target))
		}
		teamID := parseCodesignTeamID(detail.Stderr)
		if teamID == "" {
			teamID = parseCodesignTeamID(detail.Stdout)
		}
		if teamID != expectedTeamID {
			return fmt.Errorf("team identifier mismatch for %s: got %q, want %q", filepath.Base(target), teamID, expectedTeamID)
		}
	}
	return nil
}

func parseCodesignTeamID(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "TeamIdentifier="); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func executeReviewedAppBinary(binary string, spec rules.BinaryUninstaller, home string) error {
	program := "/usr/bin/env"
	args := []string{"-i", "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + home, binary}
	if spec.Elevated {
		program = "/usr/bin/osascript"
		args = []string{"-e", elevatedBinaryUninstallScript, "--", home, binary}
	}
	args = append(args, spec.Arguments...)
	result, ok := core.RunWithTimeout(program, args, 30*time.Minute)
	if !ok {
		return errors.New("official uninstall unavailable or timed out; no fallback deletion performed")
	}
	if !result.OK {
		detail := strings.TrimSpace(strings.ToValidUTF8(string(result.Stderr), "\uFFFD"))
		if detail == "" {
			detail = strings.TrimSpace(strings.ToValidUTF8(string(result.Stdout), "\uFFFD"))
		}
		if strings.Contains(detail, "Library/Containers/") && strings.Contains(strings.ToLower(detail), "operation not permitted") {
			return fmt.Errorf("official uninstall blocked by macOS container protection (grant Full Disk Access to QuickCleaner and retry): %s", detail)
		}
		return fmt.Errorf("official uninstall failed: %s", detail)
	}
	return nil
}
