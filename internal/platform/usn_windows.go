//go:build windows

package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fsctlReadUSNJournal  uint32 = 0x000900bb
	fsctlQueryUSNJournal uint32 = 0x000900f4

	usnReadBufSize    = 1024 * 1024
	usnMaxRawRecords  = 600_000
	usnMaxNameInfoBuf = 64 * 1024
)

var (
	usnKernel32     = windows.NewLazySystemDLL("kernel32.dll")
	usnOpenFileByID = usnKernel32.NewProc("OpenFileById")
)

type usnFileIDDescriptor struct {
	Size   uint32
	Type   uint32
	FileID uint64
	_      uint64 // union padding for 16-byte GUID / FILE_ID_128 (total 24 bytes)
}

func mapUSNError(err error) error {
	if err == nil {
		return nil
	}
	var errno windows.Errno
	if errors.As(err, &errno) {
		switch errno {
		case windows.ERROR_JOURNAL_NOT_ACTIVE,
			windows.ERROR_JOURNAL_DELETE_IN_PROGRESS:
			return fmt.Errorf("%w: %v", ErrUSNJournalInactive, err)
		case windows.ERROR_ACCESS_DENIED,
			windows.ERROR_PRIVILEGE_NOT_HELD,
			windows.ERROR_INVALID_FUNCTION,
			windows.ERROR_NOT_SUPPORTED,
			windows.ERROR_UNRECOGNIZED_VOLUME,
			windows.ERROR_NOT_READY,
			windows.ERROR_DEV_NOT_EXIST,
			windows.ERROR_BAD_NET_NAME:
			return fmt.Errorf("%w: %v", ErrUSNUnavailable, err)
		}
	}
	return err
}

func openUSNVolumeHandle(volume VolumeID) (windows.Handle, string, error) {
	letter, ok := volume.DriveLetter()
	if !ok || letter < 'A' || letter > 'Z' {
		return windows.InvalidHandle, "", fmt.Errorf("%w: unsupported volume %q", ErrUSNUnavailable, volume.Mount)
	}
	devPath, err := windows.UTF16PtrFromString(`\\.\` + string(letter) + ":")
	if err != nil {
		return windows.InvalidHandle, "", err
	}
	h, err := windows.CreateFile(
		devPath,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return windows.InvalidHandle, "", mapUSNError(err)
	}
	mount := usnNormalizeMount(volume.Mount)
	if mount == "" {
		mount = string(letter) + `:\`
	}
	return h, mount, nil
}

func queryUSNJournalHandle(h windows.Handle) (USNJournalInfo, error) {
	var out [56]byte
	var returned uint32
	err := windows.DeviceIoControl(
		h,
		fsctlQueryUSNJournal,
		nil,
		0,
		&out[0],
		uint32(len(out)),
		&returned,
		nil,
	)
	if err != nil {
		return USNJournalInfo{}, mapUSNError(err)
	}
	if returned < 56 {
		return USNJournalInfo{}, ErrUSNMalformed
	}
	le := binary.LittleEndian
	return USNJournalInfo{
		JournalID:      le.Uint64(out[0:8]),
		FirstUSN:       int64(le.Uint64(out[8:16])),
		NextUSN:        int64(le.Uint64(out[16:24])),
		LowestValidUSN: int64(le.Uint64(out[24:32])),
		MaxUSN:         int64(le.Uint64(out[32:40])),
	}, nil
}

// QueryUSNJournal queries the active NTFS USN journal metadata for volume.
func QueryUSNJournal(volume VolumeID) (USNJournalInfo, error) {
	h, _, err := openUSNVolumeHandle(volume)
	if err != nil {
		return USNJournalInfo{}, err
	}
	defer windows.CloseHandle(h)
	return queryUSNJournalHandle(h)
}

// ReadUSNChanges reads USN journal records from sinceUSN up to the current
// journal head and reduces them into changed paths and rescan roots.
func ReadUSNChanges(ctx context.Context, volume VolumeID, sinceJournalID uint64, sinceUSN int64, cacheDir string) (*USNChanges, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, mount, err := openUSNVolumeHandle(volume)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)

	info, err := queryUSNJournalHandle(h)
	if err != nil {
		return nil, err
	}
	if info.JournalID == 0 || info.JournalID != sinceJournalID {
		return &USNChanges{
			JournalID:        info.JournalID,
			NextUSN:          info.NextUSN,
			RequiresFullScan: true,
			FullScanReason:   "JournalIdChanged",
		}, nil
	}
	if sinceUSN < info.LowestValidUSN || sinceUSN < info.FirstUSN || sinceUSN > info.NextUSN {
		return &USNChanges{
			JournalID:        info.JournalID,
			NextUSN:          info.NextUSN,
			RequiresFullScan: true,
			FullScanReason:   "JournalWrapped",
		}, nil
	}

	buf := make([]byte, usnReadBufSize)
	var inBuf [40]byte // READ_USN_JOURNAL_DATA_V0
	le := binary.LittleEndian
	le.PutUint32(inBuf[8:12], 0xFFFFFFFF) // ReasonMask: all reasons so FRN lineage stays intact
	le.PutUint32(inBuf[12:16], 0)         // ReturnOnlyOnClose = FALSE
	le.PutUint64(inBuf[16:24], 0)         // Timeout = 0
	le.PutUint64(inBuf[24:32], 0)         // BytesToWaitFor = 0
	le.PutUint64(inBuf[32:40], info.JournalID)

	loopRes, err := readUSNLoop(ctx, info, sinceUSN, usnMaxRawRecords, func(startUSN int64) ([]byte, error) {
		le.PutUint64(inBuf[0:8], uint64(startUSN))
		var returned uint32
		callErr := windows.DeviceIoControl(
			h,
			fsctlReadUSNJournal,
			&inBuf[0],
			uint32(len(inBuf)),
			&buf[0],
			uint32(len(buf)),
			&returned,
			nil,
		)
		if callErr != nil {
			if errors.Is(callErr, windows.ERROR_HANDLE_EOF) {
				return nil, errUSNHandleEOF
			}
			if errors.Is(callErr, windows.ERROR_JOURNAL_ENTRY_DELETED) {
				return nil, errUSNJournalEntryDeleted
			}
			return nil, mapUSNError(callErr)
		}
		return buf[:returned], nil
	})
	if err != nil {
		return nil, err
	}
	if loopRes.fullScanReason != "" {
		return &USNChanges{
			JournalID:        info.JournalID,
			NextUSN:          loopRes.deliveredUSN,
			RequiresFullScan: true,
			FullScanReason:   loopRes.fullScanReason,
			RawEventCount:    loopRes.rawCount,
		}, nil
	}
	// Advance strictly to the actually delivered USN, never jumping past unread
	// [deliveredUSN, info.NextUSN) history.
	info.NextUSN = loopRes.deliveredUSN
	if len(loopRes.records) == 0 {
		return &USNChanges{
			JournalID:     info.JournalID,
			NextUSN:       info.NextUSN,
			RawEventCount: loopRes.rawCount,
			Incomplete:    loopRes.incomplete,
		}, nil
	}

	// Open the volume root directory as the OpenFileById hint handle; Win32
	// requires a file/directory handle on the target volume rather than a raw
	// volume device handle.
	hint, err := openUSNHintHandle(mount)
	if err != nil {
		return nil, mapUSNError(err)
	}
	defer windows.CloseHandle(hint)

	resolver := newUSNFRNResolver(hint, mount)
	resolver.lookupDirectory = newUSNDirectoryLookup(ctx, h)
	changes := ReduceUSNRecords(mount, cacheDir, sinceJournalID, sinceUSN, info, loopRes.records, resolver.resolve)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	changes.RawEventCount = loopRes.rawCount
	changes.Incomplete = loopRes.incomplete
	return changes, nil
}

func openUSNHintHandle(mount string) (windows.Handle, error) {
	rootPtr, err := windows.UTF16PtrFromString(mount)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(
		rootPtr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
}

type usnFRNResolver struct {
	mount           string
	lookupPath      func(uint64) (string, error)
	lookupDirectory func(uint64) (USNRecord, error)
	memo            map[uint64]usnResolvedPath
	directories     map[uint64]USNRecord
}

type usnResolvedPath struct {
	path string
	err  error
}

func newUSNFRNResolver(hint windows.Handle, mount string) *usnFRNResolver {
	mount = usnNormalizeMount(mount)
	return &usnFRNResolver{
		mount: mount,
		lookupPath: func(frn uint64) (string, error) {
			return resolveFRNByHandle(hint, mount, frn)
		},
		memo: make(map[uint64]usnResolvedPath),
	}
}

func (r *usnFRNResolver) resolve(frn uint64) (string, error) {
	if isUSNRootFRN(frn) {
		return r.mount, nil
	}
	if cached, ok := r.memo[frn]; ok {
		return cached.path, cached.err
	}
	path, err := r.lookupPath(frn)
	if r.lookupDirectory != nil && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		mftPath, mftErr := r.resolveFromMFT(frn)
		if mftErr == nil {
			path, err = mftPath, nil
		} else {
			err = fmt.Errorf("%w; FSCTL_ENUM_USN_DATA: %w", err, mftErr)
		}
	}
	r.memo[frn] = usnResolvedPath{path: path, err: err}
	return path, err
}

func resolveFRNByHandle(hint windows.Handle, mount string, frn uint64) (string, error) {
	if err := usnOpenFileByID.Find(); err != nil {
		return "", fmt.Errorf("load OpenFileById: %w", err)
	}
	desc := usnFileIDDescriptor{
		Size:   uint32(unsafe.Sizeof(usnFileIDDescriptor{})),
		Type:   0, // FileIdType
		FileID: frn,
	}
	raw, _, callErr := usnOpenFileByID.Call(
		uintptr(hint),
		uintptr(unsafe.Pointer(&desc)),
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		0,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
	)
	runtime.KeepAlive(&desc)
	fh := windows.Handle(raw)
	if fh == windows.InvalidHandle || fh == 0 {
		return "", fmt.Errorf("OpenFileById: %w", callErr)
	}
	defer windows.CloseHandle(fh)

	bufSize := 1024
	for {
		buf := make([]byte, bufSize)
		err := windows.GetFileInformationByHandleEx(fh, windows.FileNameInfo, &buf[0], uint32(len(buf)))
		if err != nil {
			if errors.Is(err, windows.ERROR_MORE_DATA) && bufSize < usnMaxNameInfoBuf {
				neededU := uint64(binary.LittleEndian.Uint32(buf[0:4])) + 4
				if neededU > uint64(bufSize) && neededU <= usnMaxNameInfoBuf {
					bufSize = int(neededU)
				} else {
					bufSize = min(bufSize*2, usnMaxNameInfoBuf)
				}
				continue
			}
			return "", fmt.Errorf("FileNameInfo: %w", err)
		}
		nameLenU := binary.LittleEndian.Uint32(buf[0:4])
		if nameLenU%2 != 0 || uint64(nameLenU) > uint64(len(buf)-4) {
			return "", errors.New("malformed FileNameInfo response")
		}
		nameLen := int(nameLenU)
		if nameLen == 0 {
			return mount, nil
		}
		units := make([]uint16, nameLen/2)
		for i := range units {
			units[i] = uint16(buf[4+i*2]) | uint16(buf[4+i*2+1])<<8
		}
		rel := strings.TrimPrefix(string(utf16.Decode(units)), `\`)
		if rel == "" {
			return mount, nil
		}
		return usnJoinPath(mount, rel), nil
	}
}
