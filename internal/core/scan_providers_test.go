package core

import (
	"encoding/json"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestFilesystemProvidersMatchUnchangedLibraryClaimsBaseline(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cache, roaming := filepath.Join(home, "Library/Caches"), filepath.Join(home, "Library/Application Support")
	for _, relative := range []string{"Google/Chrome", "Google/Other", "Microsoft Edge", "com.apple.Safari", "Firefox", "Homebrew", "pip", "claude-cli-nodejs/Cache", "claude-cli-nodejs/other", "Zed/logs", "Zed/extra", "UnknownVendor", "MyUpdater/pending", "com.apple.dt.Xcode/Downloads"} {
		if err := os.MkdirAll(filepath.Join(cache, relative), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, relative := range []string{"Google/Chrome/blob", "MyUpdater/update.zip", "loose-file"} {
		if err := os.WriteFile(filepath.Join(cache, relative), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, relative := range []string{"Google/Chrome/Default/Cache", "Google/Chrome/Default/GPUCache", "Google/Chrome/Default/Code Cache", "Google/OtherApp/Cache", "Google/OtherApp/GPUCache", "Arc/Cache", "Maka/Code Cache", "Maka/GPUCache", "Maka/DawnGraphiteCache", "Code/CachedExtensionVSIXs", "MobileSync/Backup/device-1", "Microsoft Edge/Default/GPUCache"} {
		if err := os.MkdirAll(filepath.Join(roaming, relative), 0700); err != nil {
			t.Fatal(err)
		}
	}
	s, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Path, Zh, En string
		Category     CategoryID
		Recommended  bool
		Operation    string
		Disposal     string
	}
	var actual, expected []row
	for _, target := range FilesystemScanTargets(s, map[string]string{"home": home, "local": cache, "cache": cache, "roaming": roaming}, "macos") {
		md, err := os.Lstat(target.Path)
		if err != nil || !md.IsDir() {
			continue
		}
		rel, err := filepath.Rel(root, target.Path)
		if err != nil {
			t.Fatal(err)
		}
		operation := map[OperationKind]string{OpContents: "Contents", OpTree: "Tree", OpFile: "File"}[target.Operation.Kind]
		disposal := map[cleaner.Disposal]string{cleaner.Permanent: "Permanent", cleaner.RecycleBin: "RecycleBin"}[target.Disposal]
		actual = append(actual, row{filepath.ToSlash(rel), target.Label.Get(Chinese), target.Label.Get(English), target.Category, target.Recommended, operation, disposal})
	}
	sort.Slice(actual, func(i, j int) bool { return actual[i].Path < actual[j].Path })
	data, err := os.ReadFile("../../rules/fixtures/library-claims-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		a, _ := json.MarshalIndent(actual, "", "  ")
		t.Fatalf("Rust library claims mismatch:\n%s", a)
	}
}

func TestFilesystemProvidersPreserveMixedCachesAndWindowsPrivateState(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, osName := range []string{"macos", "windows"} {
		t.Run(osName, func(t *testing.T) {
			home := t.TempDir()
			local, roaming := filepath.Join(home, "Library/Caches"), filepath.Join(home, "roaming")
			write := func(root, relative string) string {
				t.Helper()
				path := filepath.Join(root, relative)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("isolated"), 0600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			old := write(local, "Fixture-updater/update.zip")
			past := time.Now().Add(-8 * 24 * time.Hour)
			if err := os.Chtimes(old, past, past); err != nil {
				t.Fatal(err)
			}
			write(local, "Fixture-updater/pending/payload")
			write(local, "Fixture-updater/update.log")
			write(local, "Fixture-updater/Cache.db")
			write(local, "JetBrains/LocalHistory/keep")
			write(local, "CloudKit/update.zip")
			write(local, "com.apple.fixture/update.zip")
			for _, relative := range []string{"UnknownApp/Cache/data", "UnknownApp/GPUCache/data", "UnknownApp/Default/Local Storage/data", "UnknownApp/Default/IndexedDB/data", "UnknownApp/Crashpad/completed/report", "UnknownApp/Crashpad/pending/report", "Google/Chrome/User Data/Default/Cache/data", "Google/Chrome/User Data/Default/blob_storage/data", "Google/Chrome/User Data/Local State"} {
				write(roaming, relative)
			}
			if osName == "windows" {
				write(local, "Google/Chrome/User Data/Default/Cache/data")
				write(local, "Google/Chrome/User Data/Default/blob_storage/data")
			}
			got := map[string]ScanTarget{}
			for _, target := range FilesystemScanTargets(snapshot, map[string]string{"home": home, "local": local, "roaming": roaming}, osName) {
				got[target.Path] = target
			}
			if target, ok := got[old]; !ok || target.Category != UpdaterPackages || !target.Recommended || target.Operation.Kind != OpTree || target.Label.Get(English) != "Fixture · update.zip" {
				t.Fatalf("old artifact: %+v, exists=%v", target, ok)
			}
			if target, ok := got[filepath.Join(local, "Fixture-updater/pending")]; !ok || target.Recommended || target.Category != UpdaterPackages {
				t.Fatalf("fresh artifact: %+v, exists=%v", target, ok)
			}
			for _, relative := range []string{"Fixture-updater/Cache.db", "Fixture-updater/update.log", "JetBrains"} {
				target, exists := got[filepath.Join(local, relative)]
				if exists != (osName == "macos") || target.Recommended {
					t.Fatalf("ambiguous/private cache %s: %+v, exists=%v", relative, target, exists)
				}
			}
			if _, exists := got[filepath.Join(local, "Fixture-updater")]; exists {
				t.Fatal("mixed cache parent double counted")
			}
			if osName == "macos" {
				if _, exists := got[filepath.Join(local, "CloudKit")]; exists {
					t.Fatal("sensitive cache surfaced")
				}
				if _, exists := got[filepath.Join(local, "com.apple.fixture/update.zip")]; exists {
					t.Fatal("Apple service probed as third-party updater")
				}
			}
			for _, relative := range []string{"UnknownApp/Cache", "UnknownApp/GPUCache", "UnknownApp/Crashpad/completed"} {
				if target, exists := got[filepath.Join(roaming, relative)]; !exists || target.Category != UserCache || !target.Recommended {
					t.Fatalf("signature cache %s: %+v, exists=%v", relative, target, exists)
				}
			}
			for _, relative := range []string{"UnknownApp", "UnknownApp/Default/Local Storage", "UnknownApp/Default/IndexedDB", "UnknownApp/Crashpad/pending"} {
				if _, exists := got[filepath.Join(roaming, relative)]; exists {
					t.Fatalf("session/profile target: %s", relative)
				}
			}
			if osName == "windows" {
				if target := got[filepath.Join(local, "Google/Chrome/User Data/Default/Cache")]; target.Category != BrowserCache || target.Label.Get(English) != "Chrome · Default · Cache" || !target.Recommended {
					t.Fatalf("declared browser: %+v", target)
				}
				if target, exists := got[filepath.Join(local, "Google/Chrome/User Data/Default/blob_storage")]; !exists || target.Recommended {
					t.Fatalf("shown browser leaf: %+v, exists=%v", target, exists)
				}
			}
		})
	}
}

func TestWindowsDiagnosticTargetsAreManualAndShaderCacheIsUserCache(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	local := filepath.Join(root, "local")
	roaming := filepath.Join(root, "roaming")
	system := filepath.Join(root, "system")
	for _, path := range []string{home, local, roaming, system} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	targets := RulePathTargets(snapshot, map[string]string{"home": home, "local": local, "roaming": roaming, "system": system}, "windows")
	byPath := map[string]ScanTarget{}
	for _, target := range targets {
		byPath[target.Path] = target
	}
	for _, row := range []struct {
		path     string
		category CategoryID
	}{
		{filepath.Join(system, "Logs"), Logs},
		{filepath.Join(local, "CrashDumps"), Logs},
	} {
		target, ok := byPath[row.path]
		if !ok || target.Category != row.category || target.Recommended {
			t.Fatalf("diagnostic target %s: %+v, exists=%v", row.path, target, ok)
		}
	}
	shader, ok := byPath[filepath.Join(local, "D3DSCache")]
	if !ok || shader.Category != UserCache || !shader.Recommended {
		t.Fatalf("shader cache: %+v, exists=%v", shader, ok)
	}
	if got := Logs.Policy().Safety; got != "caution" {
		t.Fatalf("logs policy = %q, want caution", got)
	}
}

// Chat apps keep rebuildable caches beside chat history, received files and
// sign-in state. Smart Clean may take only the named cache leaves; anything
// else under these roots is user data.
func TestWindowsChatAppTargetsAreOnlyCacheLeaves(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home, local, roaming := filepath.Join(root, "home"), filepath.Join(root, "local"), filepath.Join(root, "roaming")
	write := func(base, relative string) {
		path := filepath.Join(base, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	profile := "Tencent/xwechat/radium/web/profiles/multitab_a1"
	caches := []string{profile + "/Cache", profile + "/Code Cache", profile + "/GPUCache", "QQ/Cache", "QQ/Code Cache"}
	for _, relative := range caches {
		write(roaming, relative+"/data_0")
	}
	for _, relative := range []string{
		profile + "/Local Storage/leveldb/x", profile + "/IndexedDB/x", profile + "/Network/Cookies", profile + "/Service Worker/Database/x",
		"Tencent/xwechat/config/x", "Tencent/xwechat/xplugin/x", "Tencent/xwechat/login/x",
		"Tencent/QQNT/x", "Tencent/QQ/x", "QQ/global/nt_data/Pic/x", "QQ/Local Storage/leveldb/x", "QQ/Network/Cookies",
	} {
		write(roaming, relative)
	}
	for _, relative := range []string{
		"xwechat_files/wxid_a/db_storage/message/message_0.db", "xwechat_files/wxid_a/msg/attach/h/2026-11/Img/x.dat", "xwechat_files/wxid_a/msg/file/2026-11/a.pdf",
		"xwechat_files/wxid_a/cache/2026-11/Message/h/Thumb/x", "xwechat_files/all_users/login/wxid_a/key_info.db",
		"Documents/WeChat Files/wxid_a/Msg/MicroMsg.db", "Documents/WeChat Files/wxid_a/FileStorage/Cache/x", "Documents/WeChat Files/wxid_a/FileStorage/Image/x",
		"Documents/Tencent Files/123/nt_qq/nt_db/nt_msg.db", "Documents/Tencent Files/123/nt_qq/nt_data/Pic/x", "Documents/Tencent Files/123/FileRecv/a.zip",
	} {
		write(home, relative)
	}
	want := map[string]bool{}
	for _, relative := range caches {
		want[filepath.Join(roaming, relative)] = true
	}
	found := map[string]bool{}
	for _, target := range FilesystemScanTargets(snapshot, map[string]string{"home": home, "local": local, "roaming": roaming}, "windows") {
		inChatRoot := false
		for _, base := range []string{filepath.Join(roaming, "Tencent"), filepath.Join(roaming, "QQ"), filepath.Join(home, "xwechat_files"), filepath.Join(home, "Documents")} {
			if target.Path == base || strings.HasPrefix(target.Path, base+string(filepath.Separator)) {
				inChatRoot = true
			}
		}
		if !inChatRoot {
			continue
		}
		if !want[target.Path] {
			t.Errorf("chat app target outside the cache leaves: %s (%s)", target.Path, target.Label.Get(English))
			continue
		}
		if target.Operation.Kind != OpContents || !target.Recommended || target.Category != UserCache {
			t.Errorf("cache leaf %s: %+v", target.Path, target)
		}
		found[target.Path] = true
	}
	for path := range want {
		if !found[path] {
			t.Errorf("cache leaf not offered: %s", path)
		}
	}
}

// macOS WeChat keeps its data in a sandbox container. Reading it without Full
// Disk Access makes macOS prompt for "data from other apps", so its targets
// exist only when the container root does, and even then only cache leaves.
func TestMacWeChatContainerTargetsNeedFullDiskAccessAndStayOnCaches(t *testing.T) {
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	containers := filepath.Join(home, "Library/Containers")
	data := filepath.Join(containers, "com.tencent.xinWeChat/Data")
	write := func(relative string) {
		path := filepath.Join(data, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	profile := "Documents/app_data/radium/web/profiles/p1"
	for _, relative := range []string{
		profile + "/Cache/data_0", "Documents/app_data/log/x.xlog", ".wxapplet/WMPF/x",
		profile + "/Local Storage/leveldb/x", profile + "/IndexedDB/x", profile + "/Service Worker/Database/x",
		"Documents/app_data/radium/users/u/x", "Documents/xwechat_files/wxid_a/db_storage/message/message_0.db",
		"Documents/xwechat_files/wxid_a/msg/attach/h/2026-11/Img/x.dat", "Documents/xwechat_files/wxid_a/cache/2026-11/x",
		"Library/Caches/x",
	} {
		write(relative)
	}
	want := map[string]bool{
		filepath.Join(data, profile, "Cache"):         true,
		filepath.Join(data, "Documents/app_data/log"): true,
		filepath.Join(data, ".wxapplet/WMPF"):         false,
	}
	under := func(roots map[string]string) map[string]ScanTarget {
		got := map[string]ScanTarget{}
		for _, target := range FilesystemScanTargets(snapshot, roots, "macos") {
			if strings.HasPrefix(target.Path, containers+string(filepath.Separator)) {
				got[target.Path] = target
			}
		}
		return got
	}
	if got := under(map[string]string{"home": home}); len(got) != 0 {
		t.Fatalf("container targets without Full Disk Access: %v", got)
	}
	got := under(map[string]string{"home": home, "app_containers": containers})
	for path, recommended := range want {
		target, ok := got[path]
		if !ok || target.Recommended != recommended || target.Operation.Kind != OpContents {
			t.Errorf("target %s: %+v, exists=%v", path, target, ok)
		}
	}
	for path := range got {
		if _, ok := want[path]; !ok {
			t.Errorf("container target outside the cache leaves: %s", path)
		}
	}
}

func TestContainerRootFollowsFullDiskAccess(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox containers")
	}
	home := t.TempDir()
	if root := UserRuleRoots(home)["app_containers"]; root != "" {
		t.Fatalf("container root without access: %q", root)
	}
	if err := os.MkdirAll(filepath.Join(home, "Library/Safari"), 0700); err != nil {
		t.Fatal(err)
	}
	if root := UserRuleRoots(home)["app_containers"]; root != filepath.Join(home, "Library/Containers") {
		t.Fatalf("container root with access: %q", root)
	}
}
