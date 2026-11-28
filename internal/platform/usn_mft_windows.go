package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const fsctlEnumUSNData uint32 = 0x000900b3

func newUSNDirectoryLookup(ctx context.Context, volume windows.Handle) func(uint64) (USNRecord, error) {
	var out [1024]byte
	return func(frn uint64) (USNRecord, error) {
		if err := ctx.Err(); err != nil {
			return USNRecord{}, err
		}
		// MFT_ENUM_DATA_V0 starts at a record number. The response can start
		// at a later entry and a reused slot can have a different sequence.
		request := [3]uint64{frn & mftRefMask, 0, math.MaxInt64}
		var returned uint32
		err := windows.DeviceIoControl(volume, fsctlEnumUSNData, (*byte)(unsafe.Pointer(&request)), uint32(unsafe.Sizeof(request)), &out[0], uint32(len(out)), &returned, nil)
		if err != nil && err != windows.ERROR_MORE_DATA {
			return USNRecord{}, err
		}
		if returned > uint32(len(out)) {
			return USNRecord{}, ErrUSNMalformed
		}
		return findUSNDirectoryRecord(out[:returned], frn)
	}
}

func findUSNDirectoryRecord(data []byte, frn uint64) (USNRecord, error) {
	if len(data) == 8 {
		return USNRecord{}, windows.ERROR_FILE_NOT_FOUND
	}
	if len(data) < 16 {
		return USNRecord{}, ErrUSNMalformed
	}
	firstLen := uint64(binary.LittleEndian.Uint32(data[8:12]))
	if firstLen < 8 || firstLen > uint64(len(data)-8) {
		return USNRecord{}, ErrUSNMalformed
	}
	// Enumeration is ordered by record number, so only the first result can match.
	_, records, err := ParseUSNRecords(data[:8+int(firstLen)])
	if err != nil {
		return USNRecord{}, err
	}
	if records[0].FileRef != frn {
		return USNRecord{}, windows.ERROR_FILE_NOT_FOUND
	}
	return records[0], nil
}

func (r *usnFRNResolver) resolveFromMFT(frn uint64) (string, error) {
	type segment struct {
		frn  uint64
		name string
	}
	var segments []segment
	seen := make(map[uint64]struct{})
	base := ""
	for len(segments) < usnMaxParentDepth && !isUSNRootFRN(frn) {
		if cached, ok := r.memo[frn]; ok && cached.err == nil && cached.path != "" {
			base = cached.path
			break
		}
		if _, ok := seen[frn]; ok {
			return "", errUSNParentCycle
		}
		seen[frn] = struct{}{}
		rec, ok := r.directories[frn]
		if !ok {
			var err error
			rec, err = r.lookupDirectory(frn)
			if err != nil {
				return "", fmt.Errorf("directory frn=%#x: %w", frn, err)
			}
			if rec.FileRef != frn || rec.ParentFileRef == 0 ||
				rec.FileAttributes&(usnFileAttrDirectory|usnFileAttrReparsePoint) != usnFileAttrDirectory ||
				!validUSNDirectoryName(rec.Name) {
				return "", ErrUSNMalformed
			}
			if r.directories == nil {
				r.directories = make(map[uint64]USNRecord)
			}
			r.directories[frn] = rec
		}
		segments = append(segments, segment{frn: frn, name: rec.Name})
		frn = rec.ParentFileRef
	}
	if base == "" {
		if !isUSNRootFRN(frn) {
			return "", errUSNParentDepth
		}
		base = r.mount
	}
	path := base
	for i := len(segments) - 1; i >= 0; i-- {
		path = usnJoinPath(path, segments[i].name)
		if r.memo == nil {
			r.memo = make(map[uint64]usnResolvedPath)
		}
		r.memo[segments[i].frn] = usnResolvedPath{path: path}
	}
	return path, nil
}

func validUSNDirectoryName(name string) bool {
	// The reconstructed path goes through Win32 path handling.
	return usnValidName(name) && filepath.IsLocal(name) && !strings.ContainsAny(name, `"<>|?*`) &&
		strings.TrimRight(name, ". ") == name && strings.TrimSpace(name) == name
}
