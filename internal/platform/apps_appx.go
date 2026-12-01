package platform

import (
	"encoding/xml"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

type appxPackageInfo struct {
	Name              string
	FullName          string
	FamilyName        string
	Version           string
	DisplayName       string
	Publisher         string
	InstallLocation   string
	LogoPath          string
	InstalledTicks    int64
	SignatureKind     int32
	IsFramework       bool
	IsResourcePackage bool
	IsOptional        bool
	HasExternalPath   bool
	HasAppListEntry   bool
}

const (
	appxSigNone       int32 = 0
	appxSigDeveloper  int32 = 1
	appxSigEnterprise int32 = 2
	appxSigStore      int32 = 3
	appxSigSystem     int32 = 4
)

// ValidAppxPackageFullName validates the Windows package full name grammar
// (Name_Version_Architecture_ResourceId_PublisherId) without shell metacharacters.
func ValidAppxPackageFullName(s string) bool {
	if len(s) < 5 || len(s) > 255 {
		return false
	}
	if strings.Count(s, "_") < 4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' || c == '+'
		if !ok {
			return false
		}
	}
	return true
}

func appxProtectedPackageName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "microsoft.windowsstore",
		"microsoft.desktopappinstaller",
		"microsoft.sechealthui",
		"microsoft.storepurchaseapp",
		"microsoft.windows.shellexperiencehost",
		"microsoft.windows.startmenuexperiencehost",
		"microsoft.aad.brokerplugin",
		"microsoft.accountscontrol",
		"microsoft.windows.cloudexperiencehost",
		"microsoft.lockapp",
		"microsoft.windows.search",
		"microsoftwindows.client.cbs":
		return true
	}
	return false
}

func appxIsSystemAppsPath(installPath, systemRoot string) bool {
	if installPath == "" {
		return false
	}
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(installPath), "/", `\`))
	sys := strings.ToLower(strings.ReplaceAll(strings.TrimRight(strings.TrimSpace(systemRoot), `\/`), "/", `\`))
	if sys == "" {
		sys = `c:\windows`
	}
	return strings.HasPrefix(norm, sys+`\systemapps\`) || strings.HasPrefix(norm, sys+`\systemresources\`)
}

func appxFileURIToPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "file") {
		return ""
	}
	path := parsed.Path
	if unescaped, err := url.PathUnescape(path); err == nil {
		path = unescaped
	}
	if len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	return strings.ReplaceAll(path, "/", `\`)
}

// appxFileTimeToInstallDate converts a WinRT Windows.Foundation.DateTime
// (100-nanosecond ticks since 1601-01-01 UTC) into YYYYMMDD local time.
func appxFileTimeToInstallDate(ticks int64) *string {
	const epochDiffTicks = 116444736000000000
	if ticks <= epochDiffTicks {
		return nil
	}
	secs := (ticks - epochDiffTicks) / 10000000
	t := time.Unix(secs, 0).Local()
	if t.Year() < 2000 || t.Year() > 2100 {
		return nil
	}
	s := t.Format("20060102")
	return &s
}

func appxCleanPublisher(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "CN=") {
		rest := strings.TrimPrefix(s, "CN=")
		if i := strings.IndexByte(rest, ','); i >= 0 {
			rest = rest[:i]
		}
		return strings.Trim(strings.TrimSpace(rest), `"`)
	}
	return s
}

func appxManifestHasVisibleApp(data []byte) (visible bool, allowExternal bool) {
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "AllowExternalContent":
			var body string
			if dec.DecodeElement(&body, &start) == nil && strings.EqualFold(strings.TrimSpace(body), "true") {
				allowExternal = true
			}
		case "VisualElements":
			hidden := false
			for _, attr := range start.Attr {
				if attr.Name.Local == "AppListEntry" && strings.EqualFold(strings.TrimSpace(attr.Value), "none") {
					hidden = true
					break
				}
			}
			if !hidden {
				visible = true
			}
		}
	}
	return visible, allowExternal
}

func appxRecordFromInfo(info appxPackageInfo, systemRoot string) (AppRecord, bool) {
	if !ValidAppxPackageFullName(info.FullName) {
		return AppRecord{}, false
	}
	if info.IsFramework || info.IsResourcePackage || info.IsOptional || info.SignatureKind == appxSigSystem {
		return AppRecord{}, false
	}
	if info.HasExternalPath || !info.HasAppListEntry {
		return AppRecord{}, false
	}
	if appxProtectedPackageName(info.Name) || appxIsSystemAppsPath(info.InstallLocation, systemRoot) {
		return AppRecord{}, false
	}
	name := strings.TrimSpace(info.DisplayName)
	if name == "" || strings.HasPrefix(strings.ToLower(name), "ms-resource:") {
		name = strings.TrimSpace(info.Name)
	}
	if name == "" {
		return AppRecord{}, false
	}
	rec := AppRecord{
		ID:                "appx:" + info.FullName,
		Name:              name,
		Version:           strings.TrimSpace(info.Version),
		Publisher:         appxCleanPublisher(info.Publisher),
		InstallDate:       appxFileTimeToInstallDate(info.InstalledTicks),
		RegistryRoot:      "SystemApp",
		RegistrySubpath:   info.FullName,
		PackageFamilyName: strings.TrimSpace(info.FamilyName),
	}
	if loc := strings.TrimSpace(info.InstallLocation); loc != "" {
		loc = filepath.Clean(loc)
		rec.InstallLocation = &loc
	}
	if logo := strings.TrimSpace(info.LogoPath); logo != "" {
		rec.DisplayIcon = &logo
	}
	return rec, true
}
