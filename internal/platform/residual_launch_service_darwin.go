package platform

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const residualLaunchServiceRemoveScript = `on run argv
	set label to item 1 of argv as text
	set plist to item 2 of argv as text
	set helper to item 3 of argv as text
	set cmd to "/bin/launchctl print " & quoted form of ("system/" & label) & " >/dev/null 2>&1; "
	set cmd to cmd & "if [ $? -eq 0 ]; then /bin/launchctl bootout " & quoted form of ("system/" & label) & " >/dev/null 2>&1 || exit 2; fi; "
	set cmd to cmd & "/bin/rm -f " & quoted form of plist & " >/dev/null 2>&1; "
	set cmd to cmd & "/bin/rm -rf " & quoted form of helper & " >/dev/null 2>&1; "
	do shell script cmd & "exit 0" with administrator privileges
end run`

const residualLaunchServiceRootScript = `set -e
if /bin/launchctl print "system/$1" >/dev/null 2>&1; then
  /bin/launchctl bootout "system/$1" >/dev/null 2>&1
fi
/bin/rm -f "$2"
/bin/rm -rf "$3"`

// RemovePrivilegedLaunchService stops one reviewed system daemon and removes
// only its plist and helper bundle. Completion requires both paths to be absent.
func RemovePrivilegedLaunchService(ctx context.Context, label, owner, plist, helper string) bool {
	return removePrivilegedLaunchService(ctx, "/Library/LaunchDaemons", "/Library/PrivilegedHelperTools", label, owner, plist, helper, residualElevationOps{
		root: os.Geteuid() == 0, uid: os.Getuid(), run: RunCommandTreeContext,
	})
}

func removePrivilegedLaunchService(ctx context.Context, daemons, helpers, label, owner, plist, helper string, ops residualElevationOps) bool {
	if ctx.Err() != nil || ops.run == nil || !ValidBundleID(label) || !ValidBundleID(owner) || plist == "" || helper == "" {
		return false
	}
	if filepath.Clean(filepath.Dir(plist)) != filepath.Clean(daemons) ||
		!strings.EqualFold(filepath.Base(plist), label+".plist") {
		return false
	}
	base := filepath.Base(helper)
	component := strings.TrimSuffix(base, ".bundle")
	if filepath.Clean(filepath.Dir(helper)) != filepath.Clean(helpers) || !strings.HasSuffix(base, ".bundle") ||
		base == ".bundle" || !componentOwnedBy(component, owner) {
		return false
	}
	plistInfo, err := os.Lstat(plist)
	if err != nil || !plistInfo.Mode().IsRegular() || plistInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	helperInfo, err := os.Lstat(helper)
	if err != nil || !helperInfo.IsDir() || helperInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	var cmd *exec.Cmd
	if ops.root {
		cmd = exec.Command("/bin/sh", "-c", residualLaunchServiceRootScript, "sh", label, plist, helper)
	} else {
		cmd = exec.Command("/usr/bin/osascript", "-", label, plist, helper)
		cmd.Stdin = strings.NewReader(residualLaunchServiceRemoveScript)
	}
	if _, complete := ops.run(ctx, cmd, 5*time.Minute); !complete {
		return false
	}
	_, plistErr := os.Lstat(plist)
	_, helperErr := os.Lstat(helper)
	return os.IsNotExist(plistErr) && os.IsNotExist(helperErr)
}

func componentOwnedBy(component, owner string) bool {
	component, owner = strings.ToLower(component), strings.ToLower(owner)
	return component == owner || strings.HasPrefix(component, owner+".")
}
