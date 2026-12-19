package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

// 卸载失败要说出「发生了什么、有没有删东西、下一步去哪」，并把退出码带出来；
// 官方卸载器的英文原文只留在日志与历史记录里。
func TestUninstallFailureNoticeExplainsAndKeepsTheCode(t *testing.T) {
	winget := uninstallFailureNotice(&residuals.UninstallerExitError{Code: 0x8a150057})
	if !strings.Contains(winget.Get(core.Chinese), "winget") || !strings.Contains(winget.Get(core.Chinese), "0x8a150057") {
		t.Fatalf("winget notice lost its code or hint: %q", winget.Get(core.Chinese))
	}
	if !strings.Contains(winget.Get(core.Chinese), "未删除") {
		t.Fatalf("winget notice does not say nothing was deleted: %q", winget.Get(core.Chinese))
	}
	// 产品自己会加 --force 重试，所以提示不该再让用户手动执行 --force
	// （那是在把程序该做的事推给人）；也不该指向「设置 → 应用」——那是同一条命令。
	if !strings.Contains(winget.Get(core.English), "0x8a150057") {
		t.Fatalf("english winget notice lost the code: %q", winget.Get(core.English))
	}
	for _, text := range []string{winget.Get(core.Chinese), winget.Get(core.English)} {
		if strings.Contains(text, "设置") || strings.Contains(text, "Settings") {
			t.Fatalf("winget notice points at the same failing command: %q", text)
		}
		if strings.Contains(text, "--force") {
			t.Fatalf("unforced notice tells the user to do what the product retries: %q", text)
		}
	}

	// 已经自动 --force 重试过仍失败时，要如实说明「已重试」，不能再提示去加 --force。
	forced := uninstallFailureNotice(&residuals.UninstallerExitError{Code: 0x8a150057, Forced: true})
	if !strings.Contains(forced.Get(core.Chinese), "已自动加 --force 重试") {
		t.Fatalf("forced notice does not admit the retry: %q", forced.Get(core.Chinese))
	}
	if !strings.Contains(forced.Get(core.Chinese), "0x8a150057") {
		t.Fatalf("forced notice lost the code: %q", forced.Get(core.Chinese))
	}

	other := uninstallFailureNotice(&residuals.UninstallerExitError{Code: 0x2})
	if strings.Contains(other.Get(core.Chinese), "winget") {
		t.Fatalf("non-winget exit code claimed winget: %q", other.Get(core.Chinese))
	}
	if !strings.Contains(other.Get(core.Chinese), "0x2") || !strings.Contains(other.Get(core.Chinese), "未删除") {
		t.Fatalf("generic exit notice = %q", other.Get(core.Chinese))
	}

	settled := uninstallFailureNotice(residuals.ErrUninstallNotSettled)
	if !strings.Contains(settled.Get(core.Chinese), "占用") {
		t.Fatalf("not-settled notice = %q", settled.Get(core.Chinese))
	}

	registered := uninstallFailureNotice(&residuals.StillRegisteredError{Name: "Copilot CLI"})
	if !strings.Contains(registered.Get(core.Chinese), "Copilot CLI") {
		t.Fatalf("registered notice lost the name: %q", registered.Get(core.Chinese))
	}

	appx := uninstallFailureNotice(&residuals.AppxUninstallError{Code: 0x80073cf3, Detail: "dependency conflict"})
	if !strings.Contains(appx.Get(core.Chinese), "0x80073cf3") || !strings.Contains(appx.Get(core.Chinese), "未删除") {
		t.Fatalf("appx notice = %q", appx.Get(core.Chinese))
	}
	if !strings.Contains(appx.Get(core.English), "0x80073cf3") || !strings.Contains(appx.Get(core.English), "nothing was deleted") {
		t.Fatalf("english appx notice = %q", appx.Get(core.English))
	}

	// 没分类的失败保留原文：给它编一句翻译会掩盖平台真正说的话。
	unknown := uninstallFailureNotice(errors.New("boom"))
	if unknown.Get(core.Chinese) != "boom" || unknown.Get(core.English) != "boom" {
		t.Fatalf("unknown error was rewritten: %q / %q", unknown.Get(core.Chinese), unknown.Get(core.English))
	}
}

func TestUninstallConfirmationDialogMatchesRustReference(t *testing.T) {
	r, _ := testRoot(t)
	loc := "/Applications/Example.app"
	uninstall := "example-uninstaller"
	r.installed = []residuals.InstalledApp{{
		ID:              "com.example.app",
		Name:            "Example",
		InstallLocation: &loc,
		UninstallString: &uninstall,
		EstimatedSize:   1024 * 1024 * 42,
	}}
	r.requestUninstall("com.example.app")
	if !r.confirming {
		t.Fatal("requestUninstall did not open confirmation dialog")
	}
	if r.confirmation.Kind != 2 /* ConfirmUninstall */ {
		t.Fatalf("unexpected kind: %v", r.confirmation.Kind)
	}
	titleZh := r.confirmation.Title.Get(core.Chinese)
	titleEn := r.confirmation.Title.Get(core.English)
	if titleZh != "确认卸载「Example」？" {
		t.Fatalf("titleZh does not match Rust reference: %q", titleZh)
	}
	if titleEn != "Uninstall \"Example\"?" {
		t.Fatalf("titleEn does not match Rust reference: %q", titleEn)
	}
	bodyZh := r.confirmation.Body.Get(core.Chinese)
	bodyEn := r.confirmation.Body.Get(core.English)
	if bodyZh == "" || !strings.Contains(bodyZh, "Example") {
		t.Fatalf("bodyZh empty or missing app name: %q", bodyZh)
	}
	if bodyEn == "" || !strings.Contains(bodyEn, "Example") {
		t.Fatalf("bodyEn empty or missing app name: %q", bodyEn)
	}
	detailZh := r.confirmation.Detail.Get(core.Chinese)
	if !strings.Contains(detailZh, "卸载成功后会列出关联配置与缓存") {
		t.Fatalf("detailZh missing residual explanation: %q", detailZh)
	}
}

func TestUninstallSuccessDoesNotLeaveResidualWarningBanner(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native residual verification is only available on macOS and Windows")
	}
	r, q := testRoot(t)
	loc := filepath.Join(t.TempDir(), "Example.app")
	uninstall := "example-uninstaller"
	if err := os.Mkdir(loc, 0o755); err != nil {
		t.Fatal(err)
	}
	r.installed = []residuals.InstalledApp{{
		ID:              "com.example.app",
		Name:            "Example",
		InstallLocation: &loc,
		UninstallString: &uninstall,
	}}
	r.uninstallApp = func(residuals.InstalledApp) error { return nil }
	r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return residuals.ResidualScanResult{AppName: "Example"}, nil
	}
	r.requestUninstall("com.example.app")
	if !r.confirming {
		t.Fatal("confirmation did not open")
	}
	r.resolveConfirmation(r.confirmation.ID, true)
	if r.job == nil {
		t.Fatalf("uninstall job never started (confirming=%v notice=%q)", r.confirming, r.apps.Notice.Get(core.Chinese))
	}
	// dispatch progress and completion
	dispatchNext(t, q) // phase: removing
	dispatchNext(t, q) // phase: verifying
	dispatchNext(t, q) // completion
	if r.apps.Notice.Get(core.Chinese) != "" {
		t.Fatalf("uninstall success left a warning banner on AppsPage: %q", r.apps.Notice.Get(core.Chinese))
	}
	if !strings.Contains(r.dashboard.StatusText, "Example") || (!strings.Contains(r.dashboard.StatusText, "uninstaller finished") && !strings.Contains(r.dashboard.StatusText, "卸载程序已完成")) {
		t.Fatalf("status text did not report uninstaller finished: %q", r.dashboard.StatusText)
	}
}

func TestResidualCleanClearsNotice(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native residual verification is only available on macOS and Windows")
	}
	r, q := testRoot(t)
	app := residuals.InstalledApp{ID: "example", Name: "Example"}
	gone := filepath.Join(t.TempDir(), "already-gone")
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: gone}, residuals.ResidualCacheDir)
	r.showResiduals(residuals.ResidualScanResult{AppName: app.Name, Items: []residuals.ResidualItem{item}}, &app)
	r.residualAuthority = func(context.Context, residuals.InstalledApp, []residuals.ResidualItem) bool { return true }
	r.apps.Notice = core.NewText("历史提示", "historical notice")
	r.requestResidualClean()
	dispatchNext(t, q)
	if r.apps.Notice.Get(core.Chinese) != "" {
		t.Fatalf("successful residual clean did not clear notice: %q", r.apps.Notice.Get(core.Chinese))
	}
}

// 卸载成功直接从列表删行，不再重扫清单：残留的快捷方式/缓存目录会让
// ListInstalledApps 把已卸载的应用重新「发现」回来，行必须靠移除消失。
func TestSuccessfulUninstallDropsTheRowWithoutRescan(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native residual verification is only available on macOS and Windows")
	}
	r, q := testRoot(t)
	loc := filepath.Join(t.TempDir(), "Example")
	uninstall := "example-uninstaller"
	if err := os.MkdirAll(loc, 0o755); err != nil {
		t.Fatal(err)
	}
	r.installed = []residuals.InstalledApp{
		{ID: "com.example.app", Name: "Example", InstallLocation: &loc, UninstallString: &uninstall},
		{ID: "dev.other.app", Name: "Other"},
	}
	r.rebuildApps()
	r.uninstallApp = func(residuals.InstalledApp) error { return nil }
	r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return residuals.ResidualScanResult{}, nil
	}
	r.requestUninstall("com.example.app")
	if !r.confirming {
		t.Fatal("confirmation did not open")
	}
	r.resolveConfirmation(r.confirmation.ID, true)
	if r.job == nil {
		t.Fatalf("uninstall job never started (confirming=%v notice=%q)", r.confirming, r.apps.Notice.Get(core.Chinese))
	}
	// 残留复核阶段的相位更新也要吐掉，最终 finish 才结算结果。
	for i := 0; i < 8 && !r.apps.ResidualsOpen; i++ {
		dispatchNext(t, q)
	}
	deadline := time.After(5 * time.Second)
	for !r.apps.ResidualsOpen {
		select {
		case fn := <-q:
			fn()
		case <-deadline:
			t.Fatal("residual review never opened")
		}
	}
	for _, inst := range r.installed {
		if inst.ID == "com.example.app" {
			t.Fatal("uninstalled app survived in the list")
		}
	}
	if len(r.installed) != 1 || r.dashboard.AppCount != 1 {
		t.Fatalf("list = %v apps count = %d", r.installed, r.dashboard.AppCount)
	}
}

// 「移除」/「强制卸载」走残留清理：只有程序本体确实没了才从列表撤掉这一行。
// 未登记应用逐个核验发现时记下的 ProgramPaths，已登记应用看安装目录或登记项
// 是否被清掉；只清了缓存、程序文件还在、或有选中项没删掉，都必须保留这一行。
func TestResidualCleanDropsTheRowOnlyWhenTheProgramIsGone(t *testing.T) {
	dir := t.TempDir()
	exe, companion := filepath.Join(dir, "Magpie.exe"), filepath.Join(dir, "Magpie.dll")
	cache := filepath.Join(dir, "cache")
	file := func(p string) residuals.ResidualItem {
		return residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: p}, residuals.ResidualInstallDir)
	}
	cacheItem := residuals.PossibleResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: cache}, residuals.ResidualAppDataDir)
	installDir := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: filepath.Join(dir, "Example")}, residuals.ResidualInstallDir)
	portable := residuals.InstalledApp{ID: "discovered:magpie", Name: "Magpie", RegistryRoot: residuals.AppUnregistered,
		Discovery: &residuals.AppDiscovery{Executable: exe, ProgramPaths: []string{exe, companion}}}
	registered := residuals.InstalledApp{ID: "registered:example", Name: "Example"}
	cases := []struct {
		name     string
		app      residuals.InstalledApp
		items    []residuals.ResidualItem
		selected []int
		survive  []string // paths the cleaner fails to remove
		wantGone bool
	}{
		// The scan lists only the executable; the companion is gone too, and the
		// row must still leave the list without any InstallDir/UninstallEntry label.
		{"portable program files absent", portable, []residuals.ResidualItem{file(exe), cacheItem}, []int{0, 1}, nil, true},
		{"portable companion still present", portable, []residuals.ResidualItem{file(exe)}, []int{0}, []string{companion}, false},
		{"portable selected item failed", portable, []residuals.ResidualItem{file(exe), cacheItem}, []int{0, 1}, []string{cache}, false},
		{"registered install dir cleaned", registered, []residuals.ResidualItem{installDir, cacheItem}, []int{0}, nil, true},
		{"registered only cache cleaned", registered, []residuals.ResidualItem{installDir, cacheItem}, []int{1}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			present := map[string]bool{exe: true, companion: true, cache: true, installDir.Kind.Path: true}
			for _, p := range []string{exe, companion} {
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, q := testRoot(t)
			other := residuals.InstalledApp{ID: "dev.other.app", Name: "Other"}
			r.installed = []residuals.InstalledApp{tc.app, other}
			r.rebuildApps()
			r.residualAuthority = func(context.Context, residuals.InstalledApp, []residuals.ResidualItem) bool { return true }
			r.cleanResiduals = func(_ context.Context, items []residuals.ResidualItem, _ *cleaner.CleanProgress, _ ...string) core.CleanReport {
				keep := map[string]bool{}
				for _, p := range tc.survive {
					keep[p] = true
				}
				for _, it := range items {
					if !keep[it.Kind.Path] {
						present[it.Kind.Path] = false
					}
				}
				for _, p := range []string{exe, companion} {
					if !keep[p] {
						_ = os.Remove(p)
					}
				}
				return core.CleanReport{}
			}
			r.verifyResiduals = func(_ context.Context, items []residuals.ResidualItem) ([]residuals.ResidualItem, error) {
				var remaining []residuals.ResidualItem
				for _, it := range items {
					if present[it.Kind.Path] {
						remaining = append(remaining, it)
					}
				}
				return remaining, nil
			}
			app := tc.app
			r.showResiduals(residuals.ResidualScanResult{AppName: app.Name, Items: tc.items}, &app)
			for i := range r.apps.Residuals {
				r.apps.Residuals[i].Selected = slices.Contains(tc.selected, i)
			}
			r.requestResidualClean()
			if r.job == nil {
				t.Fatal("residual clean job never started")
			}
			deadline := time.After(5 * time.Second)
			for r.apps.Cleaning {
				select {
				case fn := <-q:
					fn()
				case <-deadline:
					t.Fatal("residual clean never finished")
				}
			}
			_, listed := r.findApp(tc.app.ID)
			if listed == tc.wantGone {
				t.Fatalf("row listed=%v after residual clean, want gone=%v", listed, tc.wantGone)
			}
			if _, ok := r.findApp(other.ID); !ok {
				t.Fatal("an unrelated row left the list")
			}
		})
	}
}

func TestStillRegisteredKeepsAppAndLocalizesNotice(t *testing.T) {
	r, q := testRoot(t)
	r.settings.Language = core.Chinese
	cmd := "uninstall.exe"
	r.installed = []residuals.InstalledApp{{ID: "x", Name: "极空间", UninstallString: &cmd}}
	r.uninstallApp = func(a residuals.InstalledApp) error { return &residuals.StillRegisteredError{Name: a.Name} }
	r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return residuals.ResidualScanResult{}, nil
	}
	r.verifyResiduals = func(context.Context, []residuals.ResidualItem) ([]residuals.ResidualItem, error) { return nil, nil }
	r.requestUninstall("x")
	if !r.confirming {
		t.Fatal("missing confirmation")
	}
	r.resolveConfirmation(r.confirmation.ID, true)
	for range 3 {
		dispatchNext(t, q)
	}
	zh := r.apps.Notice.Get(core.Chinese)
	if !strings.Contains(zh, "极空间") || !strings.Contains(zh, "设置") || r.dashboard.StatusText != zh || r.apps.ResidualsOpen || len(r.installed) != 1 {
		t.Fatalf("notice=%q status=%q open=%t listed=%d", zh, r.dashboard.StatusText, r.apps.ResidualsOpen, len(r.installed))
	}
}
