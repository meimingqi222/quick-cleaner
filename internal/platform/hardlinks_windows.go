//go:build windows

package platform

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	hardlinkKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	hardlinkFindFirstNameW = hardlinkKernel32.NewProc("FindFirstFileNameW")
	hardlinkFindNextNameW  = hardlinkKernel32.NewProc("FindNextFileNameW")
)

// FileHasCrossDirHardLinks reports whether path is a regular file with hard
// links in more than one directory. The second return value is false when the
// file cannot be inspected (for example, access denied or transient error).
// Single-link files return (false, true) with a single attribute-only open.
func FileHasCrossDirHardLinks(path string) (crossDir bool, known bool) {
	crossDir, known, _, _ = FileHasCrossDirHardLinksDetail(path)
	return crossDir, known
}

// FileHasCrossDirHardLinksDetail inspects path for cross-directory hard links
// and reports whether an unknown outcome was caused by access/sharing denial
// (inaccessible=true) along with the underlying Win32 error.
func FileHasCrossDirHardLinksDetail(path string) (crossDir bool, known bool, inaccessible bool, err error) {
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, false, false, err
	}
	const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(
		wide,
		windows.FILE_READ_ATTRIBUTES,
		shareAll,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil && isHardLinkAccessOrSharingErr(err) {
		// dwDesiredAccess=0 allows querying file metadata via
		// GetFileInformationByHandle on files that deny FILE_READ_ATTRIBUTES
		// or are opened exclusively by the kernel (e.g. hives, pagefile).
		if zeroH, zeroErr := windows.CreateFile(
			wide,
			0,
			shareAll,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OPEN_REPARSE_POINT,
			0,
		); zeroErr == nil {
			h, err = zeroH, nil
		}
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, true, false, nil
		}
		return false, false, isHardLinkAccessOrSharingErr(err), err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &info)
	_ = windows.CloseHandle(h)
	if err != nil {
		return false, false, isHardLinkAccessOrSharingErr(err), err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return false, true, false, nil
	}
	if info.NumberOfLinks <= 1 {
		return false, true, false, nil
	}
	if err := hardlinkFindFirstNameW.Find(); err != nil {
		return false, false, false, err
	}
	if err := hardlinkFindNextNameW.Find(); err != nil {
		return false, false, false, err
	}

	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	fhRaw, _, callErr := hardlinkFindFirstNameW.Call(
		uintptr(unsafe.Pointer(wide)),
		0,
		uintptr(unsafe.Pointer(&n)),
		uintptr(unsafe.Pointer(&buf[0])),
	)
	runtime.KeepAlive(wide)
	if windows.Handle(fhRaw) == windows.InvalidHandle && errors.Is(callErr, windows.ERROR_MORE_DATA) && n > uint32(len(buf)) && n <= 32768 {
		buf = make([]uint16, n)
		fhRaw, _, callErr = hardlinkFindFirstNameW.Call(
			uintptr(unsafe.Pointer(wide)),
			0,
			uintptr(unsafe.Pointer(&n)),
			uintptr(unsafe.Pointer(&buf[0])),
		)
		runtime.KeepAlive(wide)
	}
	fh := windows.Handle(fhRaw)
	if fh == windows.InvalidHandle || fh == 0 {
		if errors.Is(callErr, windows.ERROR_FILE_NOT_FOUND) || errors.Is(callErr, windows.ERROR_PATH_NOT_FOUND) {
			return false, true, false, nil
		}
		return false, false, isHardLinkAccessOrSharingErr(callErr), callErr
	}
	defer windows.FindClose(fh)

	firstDir := ""
	checkLink := func(raw []uint16) bool {
		link := windows.UTF16ToString(raw)
		dir := strings.ToLower(filepath.Dir(link))
		if firstDir == "" {
			firstDir = dir
			return false
		}
		return dir != firstDir
	}
	if checkLink(buf) {
		return true, true, false, nil
	}
	for {
		n = uint32(len(buf))
		r, _, nextErr := hardlinkFindNextNameW.Call(
			uintptr(fh),
			uintptr(unsafe.Pointer(&n)),
			uintptr(unsafe.Pointer(&buf[0])),
		)
		if r == 0 {
			if errors.Is(nextErr, windows.ERROR_MORE_DATA) && n > uint32(len(buf)) && n <= 32768 {
				buf = make([]uint16, n)
				continue
			}
			if errors.Is(nextErr, windows.ERROR_HANDLE_EOF) {
				return false, true, false, nil
			}
			return false, false, isHardLinkAccessOrSharingErr(nextErr), nextErr
		}
		if checkLink(buf) {
			return true, true, false, nil
		}
	}
}

func isHardLinkAccessOrSharingErr(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

// FileHasMultipleLinks reports whether path is a regular file with more than
// one hard link, regardless of where the other links live. The second return
// value is false when the file cannot be inspected.
func FileHasMultipleLinks(path string) (multi bool, known bool) {
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, false
	}
	const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(wide, 0, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false, false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, false
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return false, true
	}
	return info.NumberOfLinks > 1, true
}
