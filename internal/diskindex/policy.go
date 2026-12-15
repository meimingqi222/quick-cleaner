package diskindex

import (
	"os"
	"strings"
	"sync/atomic"
)

// Policy supplies host/safety callbacks owned by higher-level packages so
// diskindex never imports cleaner or core directly.
type Policy struct {
	IsProtected    func(path string) bool
	WhitelistPaths func() []string
	WindowsDir     func() string
	ReleaseMemory  func()
}

var activePolicy atomic.Pointer[Policy]

// SetPolicy installs the active Policy and returns the previous value.
func SetPolicy(p Policy) Policy {
	var prev Policy
	if cur := activePolicy.Swap(&p); cur != nil {
		prev = *cur
	}
	return prev
}

func isProtectedPath(path string) bool {
	if p := activePolicy.Load(); p != nil && p.IsProtected != nil {
		return p.IsProtected(path)
	}
	return false
}

func whitelistPaths() []string {
	if p := activePolicy.Load(); p != nil && p.WhitelistPaths != nil {
		return p.WhitelistPaths()
	}
	return nil
}

func windowsDir() string {
	if p := activePolicy.Load(); p != nil && p.WindowsDir != nil {
		return p.WindowsDir()
	}
	if w, ok := os.LookupEnv("SystemRoot"); ok {
		return w
	}
	return `C:\Windows`
}

func releaseMemoryToOS() {
	if p := activePolicy.Load(); p != nil && p.ReleaseMemory != nil {
		p.ReleaseMemory()
	}
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// asciiEqFold performs ASCII-only case-insensitive equality for marker/tag names.
func asciiEqFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// IsCacheDirTagName reports whether name matches CACHEDIR.TAG (ASCII case-insensitive).
func IsCacheDirTagName(name string) bool {
	return len(name) == 12 && asciiEqFold(name, "CACHEDIR.TAG")
}

// IsNTFSMetaName reports whether name matches a reserved NTFS metadata or root swap/dump name.
func IsNTFSMetaName(name string) bool {
	name = asciiLower(name)
	if strings.HasPrefix(name, "$mft") || strings.HasPrefix(name, "dumpstack.log") {
		return true
	}
	switch name {
	case "$logfile", "$volume", "$attrdef", "$bitmap", "$boot", "$badclus", "$secure", "$upcase", "$extend",
		"pagefile.sys", "hiberfil.sys", "swapfile.sys", "system volume information":
		return true
	}
	return false
}
