package platform

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrIdentityChanged reports that the file at the path no longer matches the
// size/mtime captured before deletion. The file is kept.
var ErrIdentityChanged = errors.New("platform: file identity changed before delete")

type expectedFileIdentity struct {
	size         int64
	mtimeSeconds int64
}

// RemoveFileExclusive deletes a non-directory only if no other handle is open.
// Opening with share mode 0 is both the occupancy check and the delete handle,
// so there is no probe-then-delete window, and a file another process opened
// with FILE_SHARE_DELETE is refused instead of being unlinked under it.
// A sharing violation (errno 32) means "in use"; callers classify it.
func RemoveFileExclusive(path string) error {
	return removeExclusive(path, nil)
}

// RemoveFileExclusiveVerified additionally compares the opened handle's size
// and write time against the captured identity before marking deletion, so
// the per-leaf recheck happens at the delete instant instead of a separate
// path-based stat. A mismatch returns ErrIdentityChanged and keeps the file.
func RemoveFileExclusiveVerified(path string, size, mtimeSeconds int64) error {
	return removeExclusive(path, &expectedFileIdentity{size: size, mtimeSeconds: mtimeSeconds})
}

func removeExclusive(path string, expect *expectedFileIdentity) error {
	inUseProbeMu.RLock()
	err := removeFileExclusive(path, expect)
	inUseProbeMu.RUnlock()
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return err
	}
	// Parallel deletes and occupancy probes can hold another hardlink to
	// this file. Exclude all of our handles before reporting an external lock.
	inUseProbeMu.Lock()
	defer inUseProbeMu.Unlock()
	return removeFileExclusive(path, expect)
}

func removeFileExclusive(path string, expect *expectedFileIdentity) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, windows.DELETE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	if expect != nil {
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			_ = windows.CloseHandle(h)
			return &os.PathError{Op: "remove", Path: path, Err: err}
		}
		size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
		// 100ns ticks since 1601; FILETIME.Nanoseconds() overflows int64 here.
		ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
		mtimeSeconds := int64(ticks/10000000) - 11644473600
		if mtimeSeconds < 0 && ticks%10000000 != 0 {
			mtimeSeconds++
		}
		if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 || size != expect.size || mtimeSeconds != expect.mtimeSeconds {
			_ = windows.CloseHandle(h)
			return ErrIdentityChanged
		}
	}
	// FILE_DISPOSITION_INFO is a single BOOLEAN.
	del := byte(1)
	dispErr := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, uint32(unsafe.Sizeof(del)))
	if dispErr == nil {
		_ = windows.CloseHandle(h)
		return nil
	}
	var info windows.ByHandleFileInformation
	readonly := windows.GetFileInformationByHandle(h, &info) == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY != 0
	_ = windows.CloseHandle(h)
	if errors.Is(dispErr, windows.ERROR_USER_MAPPED_FILE) {
		return &os.PathError{Op: "remove", Path: path, Err: windows.ERROR_SHARING_VIOLATION}
	}
	if errors.Is(dispErr, windows.ERROR_ACCESS_DENIED) && !readonly && isMappedImageInUse(p) {
		return &os.PathError{Op: "remove", Path: path, Err: windows.ERROR_SHARING_VIOLATION}
	}
	return &os.PathError{Op: "remove", Path: path, Err: dispErr}
}

// A running executable or mapped DLL often has no open file handle once the PE
// loader finishes mapping it, so CreateFile(DELETE, share=0) succeeds while
// FileDispositionInfo fails with ERROR_ACCESS_DENIED via MmFlushImageSection.
func isMappedImageInUse(p *uint16) bool {
	wh, err := windows.CreateFile(p, windows.FILE_WRITE_DATA,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err == nil {
		_ = windows.CloseHandle(wh)
		return false
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_USER_MAPPED_FILE)
}
