//go:build windows

package cleaner

import (
	"os"
	"reflect"
	"syscall"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// IsLink reports whether md represents a link or Windows reparse point.
func IsLink(md os.FileInfo) bool {
	if platform.DevEnvStorageIsReparse(md) {
		return true
	}
	// Fallback reflection only for synthetic non-OS FileInfo test stubs.
	sys := md.Sys()
	if sys == nil {
		return false
	}
	if _, ok := sys.(*syscall.Win32FileAttributeData); ok {
		return false
	}
	v := reflect.ValueOf(sys)
	if v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct {
		a := v.FieldByName("FileAttributes")
		if a.IsValid() && a.CanUint() {
			return a.Uint()&0x400 != 0
		}
	}
	return false
}
