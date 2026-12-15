package platform

import "strings"

func asciiLowerMeta(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// IsNTFSMetaName reports whether name matches a reserved NTFS metadata or root
// swap/dump entry so diskindex and cleaner stay independent siblings.
func IsNTFSMetaName(name string) bool {
	name = asciiLowerMeta(name)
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
