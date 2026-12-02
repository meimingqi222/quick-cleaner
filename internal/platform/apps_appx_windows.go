//go:build windows

package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	ole "github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

var (
	winrtCombase           = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize       = winrtCombase.NewProc("RoInitialize")
	procRoUninitialize     = winrtCombase.NewProc("RoUninitialize")
	procRoActivateInstance = winrtCombase.NewProc("RoActivateInstance")
	procWinCreateString    = winrtCombase.NewProc("WindowsCreateString")
	procWinDeleteString    = winrtCombase.NewProc("WindowsDeleteString")
	procWinGetStringRawBuf = winrtCombase.NewProc("WindowsGetStringRawBuffer")

	winrtShlwapi             = windows.NewLazySystemDLL("shlwapi.dll")
	procSHLoadIndirectString = winrtShlwapi.NewProc("SHLoadIndirectString")

	winrtKernel32     = windows.NewLazySystemDLL("kernel32.dll")
	procRtlMoveMemory = winrtKernel32.NewProc("RtlMoveMemory")
)

var (
	iidIPackageManager = ole.NewGUID("{9A7D4B65-5E8F-4FC7-A2E5-7F6925CB8B53}")
	iidIPackage2       = ole.NewGUID("{A6612FB6-7688-4ACE-95FB-359538E7AA01}")
	iidIPackage3       = ole.NewGUID("{5F738B61-F86A-4917-93D1-F1EE9D3B35D9}")
	iidIPackage4       = ole.NewGUID("{65AED1AE-B95B-450C-882B-6255187F397E}")
	iidIPackage8       = ole.NewGUID("{2C584F7B-CE2A-4BE6-A093-77CFBB2A7EA1}")
	iidIStorageItem    = ole.NewGUID("{4207A996-CA2F-42F7-BDE8-8B10457A7F30}")
	iidIAsyncInfo      = ole.NewGUID("{00000036-0000-0000-C000-000000000046}")
)

type winrtObject struct{ vtable *[32]uintptr }

func (o *winrtObject) release() {
	if o != nil {
		syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o)))
	}
}

func (o *winrtObject) query(iid *ole.GUID) *winrtObject {
	if o == nil || iid == nil {
		return nil
	}
	var out *winrtObject
	hr, _, _ := syscall.SyscallN(o.vtable[0], uintptr(unsafe.Pointer(o)), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 {
		return nil
	}
	return out
}

type appxPackageVersion struct {
	Major    uint16
	Minor    uint16
	Build    uint16
	Revision uint16
}

func newHString(s string) (uintptr, error) {
	if s == "" {
		return 0, nil
	}
	utf16s, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h uintptr
	hr, _, _ := procWinCreateString.Call(uintptr(unsafe.Pointer(&utf16s[0])), uintptr(len(utf16s)-1), uintptr(unsafe.Pointer(&h)))
	runtime.KeepAlive(utf16s)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("WindowsCreateString failed: %#x", uint32(hr))
	}
	return h, nil
}

func deleteHString(h uintptr) {
	if h != 0 {
		procWinDeleteString.Call(h)
	}
}

func hstringToGo(h uintptr) string {
	if h == 0 {
		return ""
	}
	var length uint32
	ptr, _, _ := procWinGetStringRawBuf.Call(h, uintptr(unsafe.Pointer(&length)))
	if ptr == 0 || length == 0 {
		return ""
	}
	buf := make([]uint16, length)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(length)*2)
	runtime.KeepAlive(buf)
	return windows.UTF16ToString(buf)
}

func winrtCallString(obj *winrtObject, slot int) (string, bool) {
	if obj == nil {
		return "", false
	}
	var h uintptr
	hr, _, _ := syscall.SyscallN(obj.vtable[slot], uintptr(unsafe.Pointer(obj)), uintptr(unsafe.Pointer(&h)))
	if int32(hr) < 0 {
		return "", false
	}
	defer deleteHString(h)
	return hstringToGo(h), true
}

func winrtCallBool(obj *winrtObject, slot int) (bool, bool) {
	if obj == nil {
		return false, false
	}
	var b byte
	hr, _, _ := syscall.SyscallN(obj.vtable[slot], uintptr(unsafe.Pointer(obj)), uintptr(unsafe.Pointer(&b)))
	if int32(hr) < 0 {
		return false, false
	}
	return b != 0, true
}

func withWinRTPackageManager(run func(pm *winrtObject) error) error {
	if procRoInitialize.Find() != nil || procRoActivateInstance.Find() != nil {
		return fmt.Errorf("WinRT combase unavailable")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const roInitMultithreaded = 1
	hr, _, _ := procRoInitialize.Call(roInitMultithreaded)
	if int32(hr) < 0 && uint32(hr) != 0x80010106 {
		return fmt.Errorf("RoInitialize failed: %#x", uint32(hr))
	}
	if int32(hr) >= 0 {
		defer procRoUninitialize.Call()
	}
	classID, err := newHString("Windows.Management.Deployment.PackageManager")
	if err != nil {
		return err
	}
	defer deleteHString(classID)
	var inspectable *winrtObject
	hr, _, _ = procRoActivateInstance.Call(classID, uintptr(unsafe.Pointer(&inspectable)))
	if int32(hr) < 0 || inspectable == nil {
		return fmt.Errorf("RoActivateInstance(PackageManager) failed: %#x", uint32(hr))
	}
	defer inspectable.release()
	pm := inspectable.query(iidIPackageManager)
	if pm == nil {
		return fmt.Errorf("PackageManager lacks IPackageManager")
	}
	defer pm.release()
	return run(pm)
}

func appxNeedsDesktopToken(token windows.Token, expected string) (bool, error) {
	if expected == "" {
		return false, fmt.Errorf("original user SID unavailable")
	}
	current, err := token.GetTokenUser()
	if err != nil {
		return false, err
	}
	return current.User.Sid.String() != expected, nil
}

func resolveIndirectDisplayName(fullName, pkgName, raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "ms-resource:") || procSHLoadIndirectString.Find() != nil {
		return raw
	}
	rest := raw[len("ms-resource:"):]
	var candidates []string
	if strings.HasPrefix(rest, "//") {
		candidates = append(candidates, fmt.Sprintf("@{%s?%s}", fullName, raw))
	} else if strings.Contains(rest, "/") {
		trimmed := strings.TrimLeft(rest, "/")
		candidates = append(candidates,
			fmt.Sprintf("@{%s?ms-resource://%s/%s}", fullName, pkgName, trimmed),
			fmt.Sprintf("@{%s?ms-resource://%s/Resources/%s}", fullName, pkgName, trimmed),
		)
	} else {
		candidates = append(candidates,
			fmt.Sprintf("@{%s?ms-resource://%s/Resources/%s}", fullName, pkgName, rest),
			fmt.Sprintf("@{%s?ms-resource://%s/%s}", fullName, pkgName, rest),
		)
	}
	buf := make([]uint16, 1024)
	for _, expr := range candidates {
		wide, err := windows.UTF16PtrFromString(expr)
		if err != nil {
			continue
		}
		hr, _, _ := procSHLoadIndirectString.Call(uintptr(unsafe.Pointer(wide)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		runtime.KeepAlive(wide)
		if int32(hr) >= 0 {
			if out := strings.TrimSpace(windows.UTF16ToString(buf)); out != "" {
				return out
			}
		}
	}
	return raw
}

func readAppxPackageInfo(pkg *winrtObject) (appxPackageInfo, bool) {
	var info appxPackageInfo
	var pkgID *winrtObject
	hr, _, _ := syscall.SyscallN(pkg.vtable[6], uintptr(unsafe.Pointer(pkg)), uintptr(unsafe.Pointer(&pkgID)))
	if int32(hr) < 0 || pkgID == nil {
		return info, false
	}
	defer pkgID.release()

	info.Name, _ = winrtCallString(pkgID, 6)
	var ver appxPackageVersion
	if hr, _, _ := syscall.SyscallN(pkgID.vtable[7], uintptr(unsafe.Pointer(pkgID)), uintptr(unsafe.Pointer(&ver))); int32(hr) >= 0 {
		info.Version = fmt.Sprintf("%d.%d.%d.%d", ver.Major, ver.Minor, ver.Build, ver.Revision)
	}
	info.Publisher, _ = winrtCallString(pkgID, 10)
	info.FullName, _ = winrtCallString(pkgID, 12)
	info.FamilyName, _ = winrtCallString(pkgID, 13)
	info.IsFramework, _ = winrtCallBool(pkg, 8)
	if info.IsFramework {
		return info, false
	}

	if pkg2 := pkg.query(iidIPackage2); pkg2 != nil {
		defer pkg2.release()
		info.IsResourcePackage, _ = winrtCallBool(pkg2, 10)
		if info.IsResourcePackage {
			return info, false
		}
		info.DisplayName, _ = winrtCallString(pkg2, 6)
		if pub, ok := winrtCallString(pkg2, 7); ok && strings.TrimSpace(pub) != "" {
			info.Publisher = pub
		}
		var logoURI *winrtObject
		if hr, _, _ := syscall.SyscallN(pkg2.vtable[9], uintptr(unsafe.Pointer(pkg2)), uintptr(unsafe.Pointer(&logoURI))); int32(hr) >= 0 && logoURI != nil {
			if raw, ok := winrtCallString(logoURI, 6); ok {
				if p := appxFileURIToPath(raw); p != "" && iconRegular(p) {
					info.LogoPath = p
				}
			}
			logoURI.release()
		}
	}

	if pkg4 := pkg.query(iidIPackage4); pkg4 != nil {
		defer pkg4.release()
		var sig int32
		if hr, _, _ := syscall.SyscallN(pkg4.vtable[6], uintptr(unsafe.Pointer(pkg4)), uintptr(unsafe.Pointer(&sig))); int32(hr) >= 0 {
			info.SignatureKind = sig
		}
		info.IsOptional, _ = winrtCallBool(pkg4, 7)
		if info.IsOptional || info.SignatureKind == appxSigSystem {
			return info, false
		}
	}

	if pkg3 := pkg.query(iidIPackage3); pkg3 != nil {
		defer pkg3.release()
		var ticks int64
		if hr, _, _ := syscall.SyscallN(pkg3.vtable[7], uintptr(unsafe.Pointer(pkg3)), uintptr(unsafe.Pointer(&ticks))); int32(hr) >= 0 {
			info.InstalledTicks = ticks
		}
	}

	checkedEntries := false
	if pkg8 := pkg.query(iidIPackage8); pkg8 != nil {
		defer pkg8.release()
		if p, ok := winrtCallString(pkg8, 11); ok && strings.TrimSpace(p) != "" {
			info.InstallLocation = p
		} else if p, ok := winrtCallString(pkg8, 9); ok && strings.TrimSpace(p) != "" {
			info.InstallLocation = p
		}
		if ext, ok := winrtCallString(pkg8, 12); ok && strings.TrimSpace(ext) != "" {
			info.HasExternalPath = true
		}
		var list *winrtObject
		if hr, _, _ := syscall.SyscallN(pkg8.vtable[16], uintptr(unsafe.Pointer(pkg8)), uintptr(unsafe.Pointer(&list))); int32(hr) >= 0 && list != nil {
			var count uint32
			if hr2, _, _ := syscall.SyscallN(list.vtable[7], uintptr(unsafe.Pointer(list)), uintptr(unsafe.Pointer(&count))); int32(hr2) >= 0 {
				info.HasAppListEntry = count > 0
				checkedEntries = true
			}
			list.release()
		}
	}

	if info.InstallLocation == "" {
		var folder *winrtObject
		if hr, _, _ := syscall.SyscallN(pkg.vtable[7], uintptr(unsafe.Pointer(pkg)), uintptr(unsafe.Pointer(&folder))); int32(hr) >= 0 && folder != nil {
			if item := folder.query(iidIStorageItem); item != nil {
				info.InstallLocation, _ = winrtCallString(item, 12)
				item.release()
			}
			folder.release()
		}
	}

	if !checkedEntries && info.InstallLocation != "" {
		if data, err := os.ReadFile(filepath.Join(info.InstallLocation, "AppxManifest.xml")); err == nil {
			vis, ext := appxManifestHasVisibleApp(data)
			info.HasAppListEntry = vis
			if ext {
				info.HasExternalPath = true
			}
		}
	}

	info.DisplayName = resolveIndirectDisplayName(info.FullName, info.Name, info.DisplayName)
	return info, true
}

// ReadWindowsStoreApps enumerates removable MSIX / Microsoft Store applications
// installed for the desktop user via Windows.Management.Deployment.PackageManager.
func ReadWindowsStoreApps(ctx context.Context) []AppRecord {
	if ctx.Err() != nil {
		return nil
	}
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	userSID, ok := UserSID()
	if !ok || userSID == "" {
		return nil
	}
	var out []AppRecord
	_ = withWinRTPackageManager(func(pm *winrtObject) error {
		sidH, err := newHString(userSID)
		if err != nil {
			return err
		}
		defer deleteHString(sidH)
		var iterable *winrtObject
		hr, _, _ := syscall.SyscallN(pm.vtable[12], uintptr(unsafe.Pointer(pm)), sidH, uintptr(unsafe.Pointer(&iterable)))
		if int32(hr) < 0 || iterable == nil {
			return fmt.Errorf("FindPackagesForUser failed: %#x", uint32(hr))
		}
		defer iterable.release()
		var iter *winrtObject
		hr, _, _ = syscall.SyscallN(iterable.vtable[6], uintptr(unsafe.Pointer(iterable)), uintptr(unsafe.Pointer(&iter)))
		if int32(hr) < 0 || iter == nil {
			return fmt.Errorf("IIterable.First failed: %#x", uint32(hr))
		}
		defer iter.release()

		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			hasCurrent, ok := winrtCallBool(iter, 7)
			if !ok || !hasCurrent {
				break
			}
			var pkg *winrtObject
			hr, _, _ = syscall.SyscallN(iter.vtable[6], uintptr(unsafe.Pointer(iter)), uintptr(unsafe.Pointer(&pkg)))
			if int32(hr) >= 0 && pkg != nil {
				if info, ok := readAppxPackageInfo(pkg); ok {
					if rec, ok := appxRecordFromInfo(info, systemRoot); ok {
						out = append(out, rec)
					}
				}
				pkg.release()
			}
			more, ok := winrtCallBool(iter, 8)
			if !ok || !more {
				break
			}
		}
		return nil
	})
	return out
}

// WindowsStoreFamilyPresent treats unknown state as present. Package data
// belongs to every version registered for the original desktop user.
func WindowsStoreFamilyPresent(family string) bool {
	sid, ok := UserSID()
	if !ok || sid == "" || family == "" {
		return true
	}
	present := true
	err := withWinRTPackageManager(func(pm *winrtObject) error {
		user, err := newHString(sid)
		if err != nil {
			return err
		}
		defer deleteHString(user)
		name, err := newHString(family)
		if err != nil {
			return err
		}
		defer deleteHString(name)
		var packages *winrtObject
		hr, _, _ := syscall.SyscallN(pm.vtable[20], uintptr(unsafe.Pointer(pm)), user, name, uintptr(unsafe.Pointer(&packages)))
		if int32(hr) < 0 || packages == nil {
			return fmt.Errorf("FindPackagesForUser by family failed: %#x", uint32(hr))
		}
		defer packages.release()
		var iter *winrtObject
		hr, _, _ = syscall.SyscallN(packages.vtable[6], uintptr(unsafe.Pointer(packages)), uintptr(unsafe.Pointer(&iter)))
		if int32(hr) < 0 || iter == nil {
			return fmt.Errorf("IIterable.First failed: %#x", uint32(hr))
		}
		defer iter.release()
		hasCurrent, known := winrtCallBool(iter, 7)
		present = !known || hasCurrent
		return nil
	})
	return err != nil || present
}

// WindowsStoreAppPresent checks whether packageFullName is still registered for
// the desktop user. Query failures conservatively report true so residual cleanup
// is never authorized when package state is unknown.
func WindowsStoreAppPresent(packageFullName string) bool {
	if !ValidAppxPackageFullName(packageFullName) {
		return true
	}
	userSID, ok := UserSID()
	if !ok || userSID == "" {
		return true
	}
	present := true
	err := withWinRTPackageManager(func(pm *winrtObject) error {
		sidH, err := newHString(userSID)
		if err != nil {
			return err
		}
		defer deleteHString(sidH)
		pkgH, err := newHString(packageFullName)
		if err != nil {
			return err
		}
		defer deleteHString(pkgH)
		var pkg *winrtObject
		hr, _, _ := syscall.SyscallN(pm.vtable[21], uintptr(unsafe.Pointer(pm)), sidH, pkgH, uintptr(unsafe.Pointer(&pkg)))
		if int32(hr) < 0 {
			if uint32(hr) == 0x80070490 { // ERROR_NOT_FOUND
				present = false
				return nil
			}
			return fmt.Errorf("FindPackageForUser failed: %#x", uint32(hr))
		}
		if pkg != nil {
			pkg.release()
			present = true
		} else {
			present = false
		}
		return nil
	})
	if err != nil {
		return true
	}
	return present
}

// UninstallWindowsStoreApp requests official MSIX/AppX removal for the desktop user.
// It never deletes files directly; callers verify absence through WindowsStoreAppPresent.
func UninstallWindowsStoreApp(packageFullName string) (uint32, string, error) {
	if !ValidAppxPackageFullName(packageFullName) {
		return 0, "", fmt.Errorf("invalid Store package identifier")
	}
	expected, _ := UserSID()
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return 0, "", err
	}
	defer token.Close()
	crossUser, err := appxNeedsDesktopToken(token, expected)
	if err != nil {
		return 0, "", err
	}
	if crossUser {
		system, err := windows.GetSystemDirectory()
		if err != nil {
			return 0, "", err
		}
		ps := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
		args := []string{
			"-NoProfile",
			"-NonInteractive",
			"-Command",
			"Remove-AppxPackage -Package '" + packageFullName + "' -ErrorAction Stop",
		}
		code, err := RunOfficialAppCommand(ps, args, "")
		return code, "", err
	}
	var resultCode uint32
	var resultDetail string
	err = withWinRTPackageManager(func(pm *winrtObject) error {
		pkgH, err := newHString(packageFullName)
		if err != nil {
			return err
		}
		defer deleteHString(pkgH)
		var op *winrtObject
		hr, _, _ := syscall.SyscallN(pm.vtable[8], uintptr(unsafe.Pointer(pm)), pkgH, uintptr(unsafe.Pointer(&op)))
		if int32(hr) < 0 || op == nil {
			resultCode = uint32(hr)
			return nil
		}
		defer op.release()
		info := op.query(iidIAsyncInfo)
		if info == nil {
			return fmt.Errorf("RemovePackageAsync lacks IAsyncInfo")
		}
		defer info.release()

		deadline := time.Now().Add(30 * time.Minute)
		var status uint32
		for {
			hr, _, _ = syscall.SyscallN(info.vtable[7], uintptr(unsafe.Pointer(info)), uintptr(unsafe.Pointer(&status)))
			if int32(hr) < 0 {
				return fmt.Errorf("IAsyncInfo.Status failed: %#x", uint32(hr))
			}
			if status != 0 { // 0 == AsyncStatus::Started
				break
			}
			if time.Now().After(deadline) {
				syscall.SyscallN(info.vtable[9], uintptr(unsafe.Pointer(info)))
				return fmt.Errorf("Store package removal timed out")
			}
			time.Sleep(100 * time.Millisecond)
		}

		var res *winrtObject
		hr, _, _ = syscall.SyscallN(op.vtable[10], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&res)))
		if int32(hr) >= 0 && res != nil {
			defer res.release()
			if text, ok := winrtCallString(res, 6); ok {
				resultDetail = strings.TrimSpace(text)
			}
			var extHR int32
			if hr2, _, _ := syscall.SyscallN(res.vtable[8], uintptr(unsafe.Pointer(res)), uintptr(unsafe.Pointer(&extHR))); int32(hr2) >= 0 && extHR < 0 {
				resultCode = uint32(extHR)
			}
		} else if int32(hr) < 0 {
			resultCode = uint32(hr)
		}
		if status != 1 && resultCode == 0 {
			var errHR int32
			if hr2, _, _ := syscall.SyscallN(info.vtable[8], uintptr(unsafe.Pointer(info)), uintptr(unsafe.Pointer(&errHR))); int32(hr2) >= 0 && errHR < 0 {
				resultCode = uint32(errHR)
			} else if status == 2 {
				return fmt.Errorf("Store package removal was cancelled")
			} else {
				return fmt.Errorf("Store package removal failed with async status %d", status)
			}
		}
		return nil
	})
	return resultCode, resultDetail, err
}
