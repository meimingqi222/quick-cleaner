package platform

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	recycleCreate      = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	recycleItem        = windows.NewLazySystemDLL("shell32.dll").NewProc("SHCreateItemFromParsingName")
	fileOperationClass = windows.GUID{Data1: 0x3ad05575, Data2: 0x8857, Data3: 0x4850, Data4: [8]byte{0x92, 0x77, 0x11, 0xb8, 0x5b, 0xdb, 0x8e, 0x09}}
	fileOperationIID   = windows.GUID{Data1: 0x947aab5f, Data2: 0x0a5c, Data3: 0x4c13, Data4: [8]byte{0xb4, 0xd6, 0x4b, 0xf7, 0x83, 0x6f, 0xc9, 0xf8}}
	shellItemIID       = windows.GUID{Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee, Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
	progressSinkIID    = windows.GUID{Data1: 0x04b0f1a7, Data2: 0x9490, Data3: 0x44bc, Data4: [8]byte{0x96, 0xe1, 0x42, 0x96, 0xa3, 0x12, 0x52, 0xe2}}
	unknownIID         = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
)

const (
	recycleOnDelete = 0x80000 // FOFX_RECYCLEONDELETE, Windows 8+
	earlyFailure    = 0x100000
	allowUndo       = 0x40
	noUI            = 0x614
	transferRecycle = 0x80 // TSF_DELETE_RECYCLE_IF_POSSIBLE
	abortDelete     = 0x80004004
)

// IFileOperationProgressSink for a single synchronous DeleteItem. Reject
// permanent deletion even if the shell retries after a failed recycle.
type recycleSink struct {
	table    *[19]uintptr
	refs     atomic.Int32
	recycled atomic.Bool
	refused  atomic.Bool
}

func beforeRecycle(s *recycleSink, flags, item uintptr) uintptr {
	if flags&transferRecycle == 0 || s.refused.Load() {
		s.refused.Store(true)
		return abortDelete
	}
	return 0
}
func afterRecycle(s *recycleSink, flags, item, hr, dest uintptr) uintptr {
	if int32(hr) < 0 || dest == 0 || flags&transferRecycle == 0 {
		s.refused.Store(true)
		return abortDelete
	}
	s.recycled.Store(true)
	return 0
}

var recycleCallbacks = func() [19]uintptr {
	cb := syscall.NewCallback
	one := cb(func(uintptr) uintptr { return 0 })
	// Unused methods still require the correct stdcall arity on 32-bit Windows.
	four := cb(func(uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	five := cb(func(uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	six := cb(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	seven := cb(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 })
	return [19]uintptr{
		cb(func(s *recycleSink, iid *windows.GUID, out **recycleSink) uintptr {
			*out = nil
			if *iid != unknownIID && *iid != progressSinkIID {
				return 0x80004002
			}
			s.refs.Add(1)
			*out = s
			return 0
		}),
		cb(func(s *recycleSink) uintptr { return uintptr(s.refs.Add(1)) }),
		cb(func(s *recycleSink) uintptr { return uintptr(s.refs.Add(-1)) }),
		one, cb(func(uintptr, uintptr) uintptr { return 0 }), // StartOperations, FinishOperations
		four, six, five, seven, five, seven, // rename, move, copy
		cb(beforeRecycle), cb(afterRecycle),
		four, cb(func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr) uintptr { return 0 }), // new
		cb(func(uintptr, uintptr, uintptr) uintptr { return 0 }), one, one, one,
	}
}()

func MoveToTrash(path string) error {
	p, err := trashPath(path)
	if err != nil {
		return err
	}
	v := windows.RtlGetVersion()
	if v.MajorVersion < 6 || v.MajorVersion == 6 && v.MinorVersion < 2 {
		return ErrTrashUnsupported
	}
	wide, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) {
		return err
	}
	defer windows.CoUninitialize()
	var pin runtime.Pinner
	defer pin.Unpin()
	var op *struct{ vt *[23]uintptr }
	hr, _, _ := recycleCreate.Call(uintptr(unsafe.Pointer(&fileOperationClass)), 0, 1, uintptr(unsafe.Pointer(&fileOperationIID)), uintptr(unsafe.Pointer(&op)))
	if int32(hr) < 0 || op == nil {
		return fmt.Errorf("CoCreateInstance(IFileOperation): %#x", uint32(hr))
	}
	defer syscall.SyscallN(op.vt[2], uintptr(unsafe.Pointer(op)))
	var item *struct{ vt *[8]uintptr }
	hr, _, _ = recycleItem.Call(uintptr(unsafe.Pointer(wide)), 0, uintptr(unsafe.Pointer(&shellItemIID)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 || item == nil {
		return fmt.Errorf("SHCreateItemFromParsingName: %#x", uint32(hr))
	}
	defer syscall.SyscallN(item.vt[2], uintptr(unsafe.Pointer(item)))
	hr, _, _ = syscall.SyscallN(op.vt[5], uintptr(unsafe.Pointer(op)), recycleOnDelete|earlyFailure|noUI|allowUndo)
	if hr != 0 {
		return ErrTrashUnsupported
	}
	sink := &recycleSink{table: &recycleCallbacks}
	sink.refs.Store(1)
	pin.Pin(sink)
	hr, _, _ = syscall.SyscallN(op.vt[18], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(item)), uintptr(unsafe.Pointer(sink)))
	if hr != 0 {
		return fmt.Errorf("DeleteItem: %#x", uint32(hr))
	}
	hr, _, _ = syscall.SyscallN(op.vt[21], uintptr(unsafe.Pointer(op)))
	if hr != 0 {
		return fmt.Errorf("PerformOperations: %#x", uint32(hr))
	}
	var aborted int32
	hr, _, _ = syscall.SyscallN(op.vt[22], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&aborted)))
	if hr != 0 || aborted != 0 || sink.refused.Load() || !sink.recycled.Load() {
		return ErrTrashUnsupported
	}
	return nil
}
