//go:build darwin

package platform

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMacBundleRegistrationEvidence(t *testing.T) {
	root := t.TempDir()
	app := macFixtureBundle(t, root, "Hidden (test).app")
	id := "com.example.Hidden"
	text := "bundle id: Hidden (0x1)\npath: " + app + " (0xa)\nidentifier: " + id + "\n"
	records, ok := macRegistrationRecords(text)
	if !ok || !reflect.DeepEqual(records[strings.ToLower(id)], []string{app}) {
		t.Fatal(records, ok)
	}
	for _, bad := range []string{"unknown output", text + strings.Repeat("-", 80) + "\nbundle id: Bad\nidentifier: com.example.bad\npath: malformed\n"} {
		if _, ok := macRegistrationRecords(bad); ok {
			t.Fatal("unknown registration accepted")
		}
	}
	read := func(string) *string { return &id }
	trash := filepath.Join(root, ".Trash")
	live, ok := macRegisteredLive(context.Background(), records, trash, read)
	if !ok || len(live) != 1 {
		t.Fatal(live, ok)
	}
	records[strings.ToLower(id)] = []string{filepath.Join(root, "stale.app")}
	live, ok = macRegisteredLive(context.Background(), records, trash, read)
	if !ok || len(live) != 0 {
		t.Fatal("stale path is not live or removal evidence", live, ok)
	}
	trashed := macFixtureBundle(t, trash, "Hidden.app")
	records[strings.ToLower(id)] = []string{trashed}
	live, ok = macRegisteredLive(context.Background(), records, trash, read)
	if !ok || len(live) != 0 {
		t.Fatal(live, ok)
	}
	records[strings.ToLower(id)] = []string{app}
	if _, ok = macRegisteredLive(context.Background(), records, trash, func(string) *string { return nil }); ok {
		t.Fatal("unknown identity must refuse whole round")
	}
	wrong := "com.example.Other"
	if _, ok = macRegisteredLive(context.Background(), records, trash, func(string) *string { return &wrong }); ok {
		t.Fatal("mismatched identity accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok = macRegisteredLive(ctx, records, trash, read); ok {
		t.Fatal("cancelled probe")
	}
	alias := filepath.Join(trash, "Alias.app")
	if err := os.Symlink(app, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	records[strings.ToLower(id)] = []string{alias}
	live, ok = macRegisteredLive(context.Background(), records, trash, read)
	if !ok || len(live) != 1 {
		t.Fatal("Trash symlink must preserve live target", live, ok)
	}
}

// 从 DMG 拖进 Applications 之后，用户常把安装盘一直挂着。挂载卷里的那份副本
// 会被 LaunchServices 登记，但它不是安装：把它当成「仍安装」，刚刚删掉主程序
// 的用户就永远清不掉残留。只排除系统确认的磁盘镜像，外置盘上的正常应用仍算安装。
func TestMacRegisteredLiveIgnoresDiskImageCopies(t *testing.T) {
	root := t.TempDir()
	id := "com.example.Dmg"
	app := macFixtureBundle(t, root, "Dmg.app")
	records := map[string][]string{strings.ToLower(id): {app}}
	trash := filepath.Join(root, ".Trash")
	read := func(string) *string { return &id }

	// 夹具在系统临时目录（数据卷），默认按安装计。
	live, ok := macRegisteredLive(context.Background(), records, trash, read)
	if !ok || len(live) != 1 {
		t.Fatalf("same-volume bundle must stay live: %v %v", live, ok)
	}

	// 同一份记录，只有确定它位于磁盘镜像时才排除。
	diskImage := func(string) (bool, bool) { return true, true }
	live, ok = macRegisteredLive(context.Background(), records, trash, read, diskImage)
	if !ok || len(live) != 0 {
		t.Fatalf("mounted image copy counted as an installation: %v %v", live, ok)
	}
	// 卷身份测不出时不能当作「不在本机」——那是 fail open，方向错在放行删除。
	live, ok = macRegisteredLive(context.Background(), records, trash, read, func(string) (bool, bool) { return false, false })
	if !ok || len(live) != 1 {
		t.Fatalf("unknown volume identity must not grant removal: %v %v", live, ok)
	}
}

// LaunchServices 也会登记缓存里的 bundle 备份：应用迁移 bundle 时留下
// `~/Library/Caches/<id>.BundleMigration/backups/*.backup.app`，它带着同一个
// bundle id。把它当成「仍安装」，刚卸载完的应用永远确认不了卸载完成。
func TestMacRegisteredLiveIgnoresCachedBundleCopies(t *testing.T) {
	home := t.TempDir()
	id := "com.example.migrated"
	backup := macFixtureBundle(t,
		filepath.Join(home, "Library", "Caches", "com.example.migrated.BundleMigration", "backups"),
		"App-1.2.3.backup.app")
	records := map[string][]string{id: {backup}}
	trash := filepath.Join(home, ".Trash")
	read := func(string) *string { return &id }
	diskImage := func(string) (bool, bool) { return false, true }

	live, ok := macRegisteredLive(context.Background(), records, trash, read, diskImage)
	if !ok || len(live) != 0 {
		t.Fatalf("cached bundle backup counted as a live installation: %v %v", live, ok)
	}
	// 真正装在 Applications 的那份仍然要算。
	installed := macFixtureBundle(t, filepath.Join(home, "Applications"), "App.app")
	records[id] = []string{installed}
	live, ok = macRegisteredLive(context.Background(), records, trash, read, diskImage)
	if !ok || len(live) != 1 {
		t.Fatalf("real installation lost: %v %v", live, ok)
	}
}
