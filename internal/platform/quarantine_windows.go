package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// QuarantineMappedImages moves DLLs under dir that a process keeps mapped
// (Explorer shell extensions survive their uninstaller) into a pending-delete
// folder on the same volume and schedules them for deletion at reboot. A
// mapped image can be renamed but not deleted, so this is what lets the rest
// of the folder go now. Only plain rename is used: a different volume, an
// open handle without delete sharing, or an unsafe quarantine path leaves the
// file in place and the caller's normal removal reports it.
func QuarantineMappedImages(dir string) (int, error) {
	if !IsElevated() {
		return 0, errors.New("scheduling deletion at reboot requires elevation")
	}
	return moveMappedImages(dir, quarantineBox, func(path string) {
		if p, err := windows.UTF16PtrFromString(path); err == nil {
			_ = windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
	})
}

func moveMappedImages(dir string, newBox func(volume string) (string, error), deleteAtReboot func(string)) (int, error) {
	var mapped []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return errors.New("link under quarantine source")
		}
		if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".dll") {
			if p, err := windows.UTF16PtrFromString(path); err == nil && isMappedImageInUse(p) {
				mapped = append(mapped, path)
			}
		}
		return nil
	})
	if err != nil || len(mapped) == 0 {
		return 0, err
	}
	box, err := newBox(filepath.VolumeName(dir))
	if err != nil {
		return 0, err
	}
	moved := 0
	for i, src := range mapped {
		dst := filepath.Join(box, strconv.Itoa(i)+"-"+filepath.Base(src))
		from, err1 := windows.UTF16PtrFromString(src)
		to, err2 := windows.UTF16PtrFromString(dst)
		if err1 != nil || err2 != nil {
			continue
		}
		// No MOVEFILE_COPY_ALLOWED: a copy would leave the mapped original.
		if windows.MoveFileEx(from, to, 0) != nil {
			continue
		}
		moved++
		deleteAtReboot(dst)
	}
	// Queued after its files so the reboot pass finds the box empty.
	deleteAtReboot(box)
	return moved, nil
}

// The box lives under ProgramData on the source volume. Every component must
// be a real directory so a planted junction cannot redirect the move.
func quarantineBox(volume string) (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(filepath.VolumeName(base), volume) {
		return "", errors.New("no quarantine on the source volume")
	}
	root := filepath.Join(base, "QuickCleaner", "PendingDelete")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	for cur := root; ; cur = filepath.Dir(cur) {
		md, err := os.Lstat(cur)
		if err != nil || !md.IsDir() || DevEnvStorageIsReparse(md) {
			return "", errors.New("unsafe quarantine path")
		}
		if filepath.Dir(cur) == cur {
			break
		}
	}
	return os.MkdirTemp(root, "remnant-")
}
