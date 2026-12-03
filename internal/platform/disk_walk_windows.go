//go:build windows

package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WindowsSubtreeEntry is one parent-first entry produced by WalkWindowsSubtree.
// Size is logical file length to match MFT scanning semantics.
type WindowsSubtreeEntry struct {
	Parent uint32
	Name   string
	IsDir  bool
	Size   uint64
	Mtime  uint32
}

// WindowsSubtreeResult holds a scanned Windows directory subtree and any nested
// directories that could not be enumerated (blocked coverage).
type WindowsSubtreeResult struct {
	Entries    []WindowsSubtreeEntry
	Incomplete []string
}

const (
	winWalkDirBufSize   = 256 * 1024
	winWalkMaxDepth     = 256
	winFileIdBothHeader = 104
)

// WalkWindowsSubtree iteratively scans root for incremental subtree updates.
// Every directory check and enumeration is bound to the same non-reparse OS
// handle, and child directories are opened relative to their verified parent
// handle via NtCreateFile(..., FILE_OPEN_REPARSE_POINT), eliminating path-based
// TOCTOU windows for symlink/junction substitution.
func WalkWindowsSubtree(ctx context.Context, root string) (WindowsSubtreeResult, error) {
	if err := ctx.Err(); err != nil {
		return WindowsSubtreeResult{}, err
	}
	root = filepath.Clean(root)

	rootH, rootInfo, err := openWindowsWalkRoot(root)
	if err != nil {
		return WindowsSubtreeResult{}, err
	}
	defer func() {
		if rootH != windows.InvalidHandle {
			_ = windows.CloseHandle(rootH)
		}
	}()

	rootName := filepath.Base(root)
	if vol := filepath.VolumeName(root); vol != "" && root == vol+string(filepath.Separator) {
		rootName = vol
	}
	isRootDir := rootInfo.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	isRootReparse := rootInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
	rootEntry := WindowsSubtreeEntry{
		Parent: 0,
		Name:   rootName,
		IsDir:  isRootDir,
		Mtime:  clampWindowsFiletime(rootInfo.LastWriteTime),
	}
	if !isRootDir {
		if !isRootReparse {
			rootEntry.Size = uint64(rootInfo.FileSizeHigh)<<32 | uint64(rootInfo.FileSizeLow)
		}
		return WindowsSubtreeResult{Entries: []WindowsSubtreeEntry{rootEntry}}, nil
	}
	// Do not descend through a reparse-point root (symlink/junction).
	if isRootReparse {
		return WindowsSubtreeResult{Entries: []WindowsSubtreeEntry{rootEntry}}, nil
	}

	buf := make([]byte, winWalkDirBufSize)
	rootItems, err := readWindowsDirHandle(ctx, rootH, buf)
	if err != nil {
		// Propagate root enumeration errors (including os.ErrPermission) so the
		// caller retains the old subtree as uncertain instead of replacing it.
		return WindowsSubtreeResult{}, wrapWinWalkErr("readdir", root, err)
	}

	result := WindowsSubtreeResult{
		Entries: make([]WindowsSubtreeEntry, 1, 1+len(rootItems)),
	}
	result.Entries[0] = rootEntry

	type pendingChild struct {
		name string
		idx  uint32
	}
	type walkFrame struct {
		handle   windows.Handle
		path     string
		idx      uint32
		depth    int
		children []pendingChild
		next     int
	}

	recordedIncomplete := make(map[string]struct{})
	markIncomplete := func(dirPath string) {
		if _, exists := recordedIncomplete[dirPath]; exists {
			return
		}
		recordedIncomplete[dirPath] = struct{}{}
		result.Incomplete = append(result.Incomplete, dirPath)
	}

	appendItems := func(parentIdx uint32, items []winDirItem) ([]pendingChild, error) {
		var subdirs []pendingChild
		for _, item := range items {
			if len(result.Entries) >= math.MaxUint32 {
				return nil, errors.New("windows subtree entry count exceeds uint32")
			}
			isReparse := item.attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
			isDir := item.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
			childIdx := uint32(len(result.Entries))
			child := WindowsSubtreeEntry{
				Parent: parentIdx,
				Name:   item.name,
				IsDir:  isDir,
				Mtime:  item.mtime,
			}
			if !isDir && !isReparse {
				child.Size = item.size
			}
			result.Entries = append(result.Entries, child)
			if isDir && !isReparse {
				subdirs = append(subdirs, pendingChild{name: item.name, idx: childIdx})
			}
		}
		return subdirs, nil
	}

	rootSubdirs, err := appendItems(0, rootItems)
	if err != nil {
		return WindowsSubtreeResult{}, err
	}

	// Transfer rootH ownership into the active ancestor stack so every frame
	// closes its handle immediately upon completion (or on early exit via defer).
	stack := []walkFrame{{
		handle:   rootH,
		path:     root,
		idx:      0,
		depth:    0,
		children: rootSubdirs,
	}}
	rootH = windows.InvalidHandle
	defer func() {
		for i := range stack {
			if stack[i].handle != windows.InvalidHandle {
				_ = windows.CloseHandle(stack[i].handle)
				stack[i].handle = windows.InvalidHandle
			}
		}
	}()

	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return WindowsSubtreeResult{}, err
		}
		top := &stack[len(stack)-1]
		if top.next >= len(top.children) {
			if top.handle != windows.InvalidHandle {
				_ = windows.CloseHandle(top.handle)
				top.handle = windows.InvalidHandle
			}
			stack = stack[:len(stack)-1]
			continue
		}
		child := top.children[top.next]
		top.next++
		childPath := filepath.Join(top.path, child.name)

		if top.depth+1 > winWalkMaxDepth {
			markIncomplete(childPath)
			continue
		}

		childH, childInfo, openErr := openWindowsWalkChildDir(top.handle, child.name)
		if openErr != nil {
			if errors.Is(openErr, fs.ErrNotExist) || errors.Is(openErr, errWinWalkNotDir) {
				continue
			}
			markIncomplete(childPath)
			continue
		}
		if childInfo.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
			childInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			// Directory was replaced with a file or junction between parent
			// enumeration and open: never traverse it.
			_ = windows.CloseHandle(childH)
			continue
		}

		items, readErr := readWindowsDirHandle(ctx, childH, buf)
		if readErr != nil {
			_ = windows.CloseHandle(childH)
			if errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded) {
				return WindowsSubtreeResult{}, readErr
			}
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			markIncomplete(childPath)
			continue
		}

		subdirs, appendErr := appendItems(child.idx, items)
		if appendErr != nil {
			_ = windows.CloseHandle(childH)
			return WindowsSubtreeResult{}, appendErr
		}
		if len(subdirs) == 0 {
			_ = windows.CloseHandle(childH)
			continue
		}
		stack = append(stack, walkFrame{
			handle:   childH,
			path:     childPath,
			idx:      child.idx,
			depth:    top.depth + 1,
			children: subdirs,
		})
	}

	return result, nil
}

var errWinWalkNotDir = errors.New("windows walk child is not a directory")

func openWindowsWalkRoot(path string) (windows.Handle, windows.ByHandleFileInformation, error) {
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, err
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT)
	h, err := windows.CreateFile(wide, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			// A plain file locked exclusively fails FILE_READ_DATA (same bit as
			// FILE_LIST_DIRECTORY). Retry attribute-only open and accept only
			// non-directories so directories never skip list-access checks.
			h2, err2 := windows.CreateFile(wide, windows.FILE_READ_ATTRIBUTES, share, nil, windows.OPEN_EXISTING, flags, 0)
			if err2 == nil {
				var info windows.ByHandleFileInformation
				if infoErr := windows.GetFileInformationByHandle(h2, &info); infoErr == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
					return h2, info, nil
				}
				_ = windows.CloseHandle(h2)
			}
		}
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, wrapWinWalkErr("open", path, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, wrapWinWalkErr("stat", path, err)
	}
	return h, info, nil
}

func openWindowsWalkChildDir(parent windows.Handle, name string) (windows.Handle, windows.ByHandleFileInformation, error) {
	us, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		Length:        uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory: parent,
		ObjectName:    us,
		Attributes:    windows.OBJ_CASE_INSENSITIVE,
	}
	var h windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	ntErr := windows.NtCreateFile(
		&h,
		windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		&oa,
		&iosb,
		nil,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		windows.FILE_OPEN,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT,
		0,
		0,
	)
	runtime.KeepAlive(us)
	runtime.KeepAlive(&oa)
	if ntErr != nil {
		if status, ok := ntErr.(windows.NTStatus); ok {
			switch status {
			case windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.STATUS_OBJECT_PATH_NOT_FOUND, windows.STATUS_DELETE_PENDING:
				return windows.InvalidHandle, windows.ByHandleFileInformation{}, fs.ErrNotExist
			case windows.STATUS_NOT_A_DIRECTORY:
				return windows.InvalidHandle, windows.ByHandleFileInformation{}, errWinWalkNotDir
			default:
				return windows.InvalidHandle, windows.ByHandleFileInformation{}, status.Errno()
			}
		}
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, ntErr
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, windows.ByHandleFileInformation{}, err
	}
	return h, info, nil
}

type winDirItem struct {
	name  string
	attrs uint32
	size  uint64
	mtime uint32
}

func readWindowsDirHandle(ctx context.Context, h windows.Handle, buf []byte) ([]winDirItem, error) {
	var out []winDirItem
	var units []uint16
	le := binary.LittleEndian
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err := windows.GetFileInformationByHandleEx(h, windows.FileIdBothDirectoryInfo, &buf[0], uint32(len(buf)))
		if err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, err
		}
		for off := 0; off < len(buf); {
			if off+winFileIdBothHeader > len(buf) {
				break
			}
			nextOff := le.Uint32(buf[off : off+4])
			lastWrite := int64(le.Uint64(buf[off+24 : off+32]))
			endOfFile := int64(le.Uint64(buf[off+40 : off+48]))
			attrs := le.Uint32(buf[off+56 : off+60])
			nameBytes := int(le.Uint32(buf[off+60 : off+64]))
			nameStart := off + winFileIdBothHeader
			if nameBytes > 0 && nameBytes%2 == 0 && nameStart+nameBytes <= len(buf) {
				nUnits := nameBytes / 2
				if cap(units) < nUnits {
					units = make([]uint16, nUnits)
				} else {
					units = units[:nUnits]
				}
				for i := range units {
					units[i] = le.Uint16(buf[nameStart+i*2 : nameStart+i*2+2])
				}
				name := string(utf16.Decode(units))
				if name != "" && name != "." && name != ".." {
					var size uint64
					if endOfFile > 0 {
						size = uint64(endOfFile)
					}
					out = append(out, winDirItem{
						name:  name,
						attrs: attrs,
						size:  size,
						mtime: clampWindowsFiletimeInt64(lastWrite),
					})
				}
			}
			if nextOff == 0 {
				break
			}
			if int(nextOff) <= 0 || off+int(nextOff) <= off || off+int(nextOff) > len(buf) {
				break
			}
			off += int(nextOff)
		}
	}
	// Keep deterministic directory order matching os.ReadDir.
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func wrapWinWalkErr(op, path string, err error) error {
	if err == nil {
		return nil
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return &os.PathError{Op: op, Path: path, Err: errno}
	}
	return &os.PathError{Op: op, Path: path, Err: err}
}

func clampWindowsFiletime(ft windows.Filetime) uint32 {
	nsec := ft.Nanoseconds()
	if nsec <= 0 {
		return 0
	}
	sec := nsec / int64(time.Second)
	if sec <= 0 {
		return 0
	}
	if uint64(sec) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(sec)
}

func clampWindowsFiletimeInt64(raw int64) uint32 {
	if raw <= 0 {
		return 0
	}
	ft := windows.Filetime{
		LowDateTime:  uint32(raw),
		HighDateTime: uint32(uint64(raw) >> 32),
	}
	return clampWindowsFiletime(ft)
}

func clampWindowsMtime(t time.Time) uint32 {
	sec := t.Unix()
	if sec <= 0 {
		return 0
	}
	if uint64(sec) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(sec)
}
