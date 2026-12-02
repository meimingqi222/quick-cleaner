package platform

import (
	"context"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var msiDLL = windows.NewLazySystemDLL("msi.dll")

var (
	procMsiEnumProductsW     = msiDLL.NewProc("MsiEnumProductsW")
	procMsiGetProductInfoW   = msiDLL.NewProc("MsiGetProductInfoW")
	procMsiOpenDatabaseW     = msiDLL.NewProc("MsiOpenDatabaseW")
	procMsiDatabaseOpenViewW = msiDLL.NewProc("MsiDatabaseOpenViewW")
	procMsiViewExecute       = msiDLL.NewProc("MsiViewExecute")
	procMsiViewFetch         = msiDLL.NewProc("MsiViewFetch")
	procMsiRecordGetStringW  = msiDLL.NewProc("MsiRecordGetStringW")
	procMsiCloseHandle       = msiDLL.NewProc("MsiCloseHandle")
)

const (
	msiErrorSuccess     = 0
	msiErrorMoreData    = 234
	msiErrorNoMoreItems = 259
)

// ReadMSIProductInventory enumerates products through Windows Installer itself rather
// than trusting ARP visibility. Hidden SystemComponent entries are still real
// installed products and appear here. The legacy API covers machine products
// and the current user's products, which are the contexts QuickCleaner can
// meaningfully uninstall from the current desktop session. The output buffer
// is deliberately larger than the documented 39 characters: native MSI does
// not reliably tolerate an exactly sized buffer on all systems.
func ReadMSIProductInventory(ctx context.Context) ([]MSIProduct, bool) {
	var codes []string
	var complete bool
	// Some machines with old, partially damaged MSI registrations intermittently
	// return ERROR_INVALID_PARAMETER for one enumeration slot. Restarting the
	// enumeration is cheap and usually completes; keeping only a partial list
	// would silently hide suite components.
	for attempt := 0; attempt < 4; attempt++ {
		codes = codes[:0]
		complete = false
		for index := 0; ; index++ {
			if ctx.Err() != nil {
				break
			}
			buf := make([]uint16, 64)
			ret, _, _ := procMsiEnumProductsW.Call(uintptr(index), uintptr(unsafe.Pointer(&buf[0])))
			if ret == msiErrorNoMoreItems {
				complete = true
				break
			}
			if ret != msiErrorSuccess {
				break
			}
			if code := windows.UTF16ToString(buf); code != "" {
				codes = append(codes, code)
			}
		}
		if complete || ctx.Err() != nil {
			break
		}
	}
	out := make([]MSIProduct, 0, len(codes))
	for _, code := range codes {
		if ctx.Err() != nil {
			break
		}
		out = append(out, readMSIProduct(code))
	}
	return out, complete && ctx.Err() == nil
}

func readMSIProduct(code string) MSIProduct {
	p := MSIProduct{
		ProductCode:     code,
		ProductName:     msiProductInfo(code, "InstalledProductName"),
		Version:         msiProductInfo(code, "VersionString"),
		Publisher:       msiProductInfo(code, "Publisher"),
		InstallLocation: msiProductInfo(code, "InstallLocation"),
		InstallSource:   msiProductInfo(code, "InstallSource"),
		LocalPackage:    msiProductInfo(code, "LocalPackage"),
		PackageCode:     msiProductInfo(code, "PackageCode"),
	}
	if p.LocalPackage != "" {
		if info, err := os.Stat(p.LocalPackage); err == nil && info.Mode().IsRegular() {
			p.CachedPackagePresent = true
		}
	}
	return p
}

// ValidateMSIProduct opens only the cached package for a product that a
// reviewed suite profile already matched. Enumeration itself stays cheap and
// does not parse hundreds of unrelated MSI databases.
func ValidateMSIProduct(p MSIProduct) MSIProduct {
	p.CachedPackageValid = false
	if p.LocalPackage == "" {
		return p
	}
	if info, err := os.Stat(p.LocalPackage); err != nil || !info.Mode().IsRegular() {
		p.CachedPackagePresent = false
		return p
	}
	p.CachedPackagePresent = true
	props, ok := readMSIPackageProperties(p.LocalPackage)
	if ok {
		p.UpgradeCode = props["UpgradeCode"]
		p.CachedPackageValid = equalGUID(props["ProductCode"], p.ProductCode)
	}
	return p
}

func equalGUID(a, b string) bool {
	if len(a) != len(b) || a == "" {
		return false
	}
	for i := range a {
		ca, cb := a[i], b[i]
		if ca >= 'a' && ca <= 'z' {
			ca -= 'a' - 'A'
		}
		if cb >= 'a' && cb <= 'z' {
			cb -= 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func msiProductInfo(product, property string) string {
	productPtr, err := windows.UTF16PtrFromString(product)
	if err != nil {
		return ""
	}
	propertyPtr, err := windows.UTF16PtrFromString(property)
	if err != nil {
		return ""
	}
	size := uint32(256)
	for range 4 {
		buf := make([]uint16, size+1)
		ret, _, _ := procMsiGetProductInfoW.Call(
			uintptr(unsafe.Pointer(productPtr)),
			uintptr(unsafe.Pointer(propertyPtr)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
		)
		if ret == msiErrorSuccess {
			return windows.UTF16ToString(buf)
		}
		if ret != msiErrorMoreData || size == 0 || size > 32768 {
			return ""
		}
		size++
	}
	return ""
}

func readMSIPackageProperties(path string) (map[string]string, bool) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, false
	}
	var database uintptr
	ret, _, _ := procMsiOpenDatabaseW.Call(uintptr(unsafe.Pointer(pathPtr)), 0, uintptr(unsafe.Pointer(&database)))
	if ret != msiErrorSuccess || database == 0 {
		return nil, false
	}
	defer procMsiCloseHandle.Call(database)
	queryPtr, err := windows.UTF16PtrFromString("SELECT `Property`, `Value` FROM `Property`")
	if err != nil {
		return nil, false
	}
	var view uintptr
	ret, _, _ = procMsiDatabaseOpenViewW.Call(database, uintptr(unsafe.Pointer(queryPtr)), uintptr(unsafe.Pointer(&view)))
	if ret != msiErrorSuccess || view == 0 {
		return nil, false
	}
	defer procMsiCloseHandle.Call(view)
	ret, _, _ = procMsiViewExecute.Call(view, 0)
	if ret != msiErrorSuccess {
		return nil, false
	}
	props := map[string]string{}
	for {
		var record uintptr
		ret, _, _ = procMsiViewFetch.Call(view, uintptr(unsafe.Pointer(&record)))
		if ret != msiErrorSuccess || record == 0 {
			break
		}
		name := msiRecordString(record, 1)
		value := msiRecordString(record, 2)
		procMsiCloseHandle.Call(record)
		if name != "" {
			props[name] = value
		}
	}
	return props, len(props) > 0
}

func msiRecordString(record uintptr, field uint) string {
	size := uint32(256)
	for range 4 {
		buf := make([]uint16, size+1)
		ret, _, _ := procMsiRecordGetStringW.Call(record, uintptr(field), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
		if ret == msiErrorSuccess {
			return windows.UTF16ToString(buf)
		}
		if ret != msiErrorMoreData || size == 0 || size > 32768 {
			return ""
		}
		size++
	}
	return ""
}

// MSIProductInstalled uses Windows Installer state, not the presence of an ARP
// row, because suite components are often hidden or marked NoRemove.
func MSIProductInstalled(productCode string) bool {
	product, err := windows.UTF16PtrFromString(productCode)
	if err != nil {
		return true
	}
	property, _ := windows.UTF16PtrFromString("InstalledProductName")
	var size uint32
	status, _, _ := procMsiGetProductInfoW.Call(uintptr(unsafe.Pointer(product)), uintptr(unsafe.Pointer(property)), 0, uintptr(unsafe.Pointer(&size)))
	return status != uintptr(windows.ERROR_UNKNOWN_PRODUCT)
}

// ReadMSIProduct re-reads one product immediately before use. Recovery
// execution must not trust scan-time cache validation without this refresh.
func ReadMSIProduct(productCode string) (MSIProduct, bool) {
	if !MSIProductInstalled(productCode) {
		return MSIProduct{}, false
	}
	return ValidateMSIProduct(readMSIProduct(productCode)), true
}

func MsiExecPath() string {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return ""
	}
	return filepath.Join(system, "msiexec.exe")
}
