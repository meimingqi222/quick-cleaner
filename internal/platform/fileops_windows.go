package platform

import (
	"fmt"
	"os"
	"path/filepath"

	"strings"
	"syscall"
	"time"
)

var fileopsShell = syscall.NewLazyDLL("shell32.dll")

var shellEmptyRecycle = fileopsShell.NewProc("SHEmptyRecycleBinW")

func fileopsProcessToken() (syscall.Token, error) {
	p, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, err
	}
	var token syscall.Token
	err = syscall.OpenProcessToken(p, syscall.TOKEN_QUERY, &token)
	return token, err
}

func fileopsProcessSID() (string, bool) {
	t, err := fileopsProcessToken()
	if err != nil {
		return "", false
	}
	defer t.Close()
	u, err := t.GetTokenUser()
	if err != nil {
		return "", false
	}
	s, err := u.User.Sid.String()
	return s, err == nil
}

func ForceDeleteAccess(path string) bool {
	if !IsElevated() {
		return false
	}
	run := func(tool string, args ...string) bool {
		cmd, ok := ToolCommand(tool, args)
		if !ok {
			return false
		}
		result, ok := RunCommandTree(cmd, 2*time.Second)
		return ok && result.OK
	}
	_ = run("takeown", "/f", path, "/a")
	args := []string{path}
	if sid, ok := fileopsProcessSID(); ok {
		args = append(args, "/remove:d", "*"+sid)
	}
	args = append(args, "/remove:d", "*S-1-1-0", "/c", "/q", "/l")
	removed := run("icacls", args...)
	granted := run("icacls", path, "/grant", "*S-1-5-32-544:F", "/c", "/q", "/l")
	return removed || granted
}

// The shell belongs to the process account. Cross-account elevation must not
// empty that administrator's recycle bin instead of the original user's bin.
func currentUID() string        { return "" }
func IsVolumeTrash(string) bool { return false }
func EmptyTrashShell() error {
	real, hasReal := UserSID()
	process, hasProcess := fileopsProcessSID()
	if !hasReal || !hasProcess || real != process {
		return nil
	}
	hr, _, _ := shellEmptyRecycle.Call(0, 0, 7)
	if uint32(hr) != 0 && uint32(hr) != 0x8000FFFF {
		return fmt.Errorf("SHEmptyRecycleBinW: 0x%08X", uint32(hr))
	}
	return nil
}

func trashDirectories() []string {
	sid, ok := UserSID()
	if !ok || !strings.HasPrefix(sid, "S-1-") {
		return nil
	}
	for _, r := range sid {
		if r != 'S' && r != '-' && (r < '0' || r > '9') {
			return nil
		}
	}
	var dirs []string
	for drive := 'A'; drive <= 'Z'; drive++ {
		dirs = append(dirs, filepath.Join(string(drive)+`:\$Recycle.Bin`, sid))
	}
	return dirs
}

func IsSystemTrash(path string) bool { return strings.Contains(strings.ToLower(path), "$recycle.bin") }

// IsPerDriveTrash reports one drive's recycle bin for the original user.
// Emptying the shell bin once does not cover every drive, so each listed bin
// is emptied on its own.
func IsPerDriveTrash(path string) bool {
	sid, ok := UserSID()
	if !ok {
		return false
	}
	return strings.EqualFold(filepath.Base(path), sid) && strings.EqualFold(filepath.Base(filepath.Dir(path)), "$Recycle.Bin")
}
func IsRecycleJunkEntry(name string) bool       { return !strings.EqualFold(name, "desktop.ini") }
func AllocatedFileSize(info os.FileInfo) uint64 { return logicalFileSize(info) }
