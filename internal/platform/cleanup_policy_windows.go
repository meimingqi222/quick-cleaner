package platform

import (
	ole "github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"runtime"
	"syscall"
)

// UpdateCacheIdle never stops services or changes their startup policy.
func UpdateCacheIdle() bool {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(scm)
	name, _ := windows.UTF16PtrFromString("wuauserv")
	svc, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(svc)
	var status windows.SERVICE_STATUS
	if windows.QueryServiceStatus(svc, &status) != nil {
		return false
	}
	return updateCacheAvailable(status.CurrentState, installerIdle)
}

func updateCacheAvailable(state uint32, idle func() bool) bool {
	switch state {
	case windows.SERVICE_STOPPED:
		return true
	case windows.SERVICE_RUNNING:
		return idle()
	default:
		return false
	}
}

// BITS and Delivery Optimization also serve unrelated clients. Query WUA
// for installation activity instead of treating a running service as busy.
func installerIdle() bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) {
		return false
	}
	defer windows.CoUninitialize()
	obj, err := oleutil.CreateObject("Microsoft.Update.Session")
	if err != nil {
		return false
	}
	defer obj.Release()
	session, err := obj.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return false
	}
	defer session.Release()
	inst, err := oleutil.CallMethod(session, "CreateUpdateInstaller")
	if err != nil {
		return false
	}
	defer inst.Clear()
	if inst.ToIDispatch() == nil {
		return false
	}
	busy, err := oleutil.GetProperty(inst.ToIDispatch(), "IsBusy")
	if err != nil {
		return false
	}
	defer busy.Clear()
	return busy.VT == ole.VT_BOOL && busy.Val == 0
}

func SystemWindowsDirectory() string {
	dir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return ""
	}
	return dir
}

func LongCleanupPath(path string) (string, bool) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetLongPathName(ptr, &buf[0], uint32(len(buf)))
	if err == nil && n >= uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLongPathName(ptr, &buf[0], uint32(len(buf)))
	}
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}
