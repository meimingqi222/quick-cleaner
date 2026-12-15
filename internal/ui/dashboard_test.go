package ui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	appui "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func TestUpdateSidebarLabelAndClick(t *testing.T) {
	label, attention := appui.UpdateSidebarLabel(appui.English, "0.0.16", core.UpdateStatus{Kind: core.UpdateDownloaded, LatestVersion: "0.0.17"}, false)
	if label != "Restart to install 0.0.17" || !attention {
		t.Fatalf("downloaded label = %q attention %v", label, attention)
	}
	label, attention = appui.UpdateSidebarLabel(appui.Chinese, "0.0.16", core.UpdateStatus{Kind: core.UpdateChecking}, false)
	if label != "正在检查…" || attention {
		t.Fatalf("checking label = %q attention %v", label, attention)
	}
	if appui.VersionClickKind(core.UpdateStatus{Kind: core.UpdateDownloaded}, false, false) != appui.VersionClickInstall {
		t.Fatal("downloaded click")
	}
	if appui.VersionClickKind(core.UpdateStatus{Kind: core.UpdateAvailable, LatestVersion: "9"}, false, true) != appui.VersionClickOpen {
		t.Fatal("available click")
	}
	if appui.VersionClickKind(core.UpdateStatus{Kind: core.UpdateIdle}, true, true) != appui.VersionClickIgnore {
		t.Fatal("checking click")
	}
	if appui.VersionClickKind(core.UpdateStatus{Kind: core.UpdateIdle}, false, false) != appui.VersionClickIgnore {
		t.Fatal("unpackaged click")
	}
	if appui.VersionClickKind(core.UpdateStatus{Kind: core.UpdateIdle}, false, true) != appui.VersionClickCheck {
		t.Fatal("idle packaged click")
	}
	clicks := 0
	s := appui.Dashboard{Language: appui.English, Version: "v0.0.16", UpdateLabel: label, UpdateAttention: true, Cleanable: "0 B", Freed: "0 B"}
	s.UpdateLabel = "Restart to install 0.0.17"
	tt := ui.NewTester(func(c *ui.Context) { s.Render(c, appui.DashboardActions{CheckUpdates: func() { clicks++ }}) }, 1280, 880)
	if err := tt.Click("Restart to install 0.0.17"); err != nil {
		t.Fatal(err)
	}
	if clicks != 1 {
		t.Fatalf("version clicks = %d", clicks)
	}
}

func TestDashboardActions(t *testing.T) {
	for _, tc := range []struct {
		name, circle string
		snapshot     appui.Dashboard
		wantScans    int
		wantRoutes   int
		wantReview   bool
	}{
		{name: "idle", circle: "Click to Start Scan", wantScans: 2},
		{name: "empty", circle: "No Junk Found", snapshot: appui.Dashboard{Scanned: true}, wantScans: 1, wantRoutes: 1},
		{name: "found", circle: "Cleanable Found", snapshot: appui.Dashboard{Scanned: true, HasJunk: true}, wantScans: 1, wantRoutes: 1, wantReview: true},
		{name: "scanning", circle: "Checking system caches and dev leftovers", snapshot: appui.Dashboard{Scanning: true}},
		{name: "cleaning", circle: "Permanently removing selected items", snapshot: appui.Dashboard{Scanned: true, HasJunk: true, Cleaning: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.snapshot
			s.Language, s.Cleanable, s.Freed = appui.English, "1.25 GB", "0 B"
			scans, routes := 0, 0
			actions := appui.DashboardActions{
				Scan: func() { scans++ },
				Navigate: func(v appui.View) {
					if v != appui.Junk {
						t.Errorf("circle/review route = %v, want Junk", v)
					}
					routes++
				},
			}
			tt := ui.NewTester(func(c *ui.Context) { s.Render(c, actions) }, 1280, 880)
			if err := tt.Click(tc.circle); err != nil {
				t.Fatal(err)
			}
			rescan := "Rescan"
			if s.Scanning || s.Cleaning {
				rescan = "Scanning…"
			}
			if err := tt.Click(rescan); err != nil {
				t.Fatal(err)
			}
			if scans != tc.wantScans || routes != tc.wantRoutes {
				t.Fatalf("scans/routes = %d/%d, want %d/%d", scans, routes, tc.wantScans, tc.wantRoutes)
			}
			if got := tt.HasText("Review & Clean Junk"); got != tc.wantReview {
				t.Fatalf("review visible = %v, want %v", got, tc.wantReview)
			}
			if tc.wantReview {
				if err := tt.Click("Review & Clean Junk"); err != nil {
					t.Fatal(err)
				}
				if routes != tc.wantRoutes+1 || scans != tc.wantScans {
					t.Fatal("review must open junk details, not start scanning or cleaning")
				}
			}
		})
	}
}

func TestDashboardCleanProgressSeparatesSkippedFromFailed(t *testing.T) {
	snap := cleaner.CleanSnapshot{TotalFiles: 10, Files: 8, Failed: 5, Ignored: 5}
	s := appui.Dashboard{Language: appui.English, Cleaning: true, CleanProgress: &snap}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderPage(c, appui.Junk, appui.DashboardActions{}, func() {}) }, 1280, 880)
	if !tt.HasText("5 skipped") || tt.HasText("5 failed") {
		t.Fatalf("in-use failures still reported as failed: %v", tt.Texts())
	}
	snap.Ignored = 3
	s.Language = appui.Chinese
	tt.Frame()
	if !tt.HasText("已跳过 3") || !tt.HasText("失败 2") {
		t.Fatalf("mixed progress counts: %v", tt.Texts())
	}
}

func TestDashboardRecycleProgress(t *testing.T) {
	snap := cleaner.CleanSnapshot{}
	s := appui.Dashboard{Language: appui.English, Cleaning: true, Recycling: true, CleanProgress: &snap}
	tt := ui.NewTester(func(c *ui.Context) { s.Render(c, appui.DashboardActions{}) }, 1280, 880)
	if !tt.HasText("Moving to the Recycle Bin") || tt.HasText("Deleting permanently") || tt.HasText("Permanently removing selected items") {
		t.Fatalf("wrong disposal mode: %v", tt.Texts())
	}
	snap.Cancelled = true
	tt.Frame()
	if !tt.HasText("Stopping…") {
		t.Fatal("recycling masked cancellation")
	}
}

func TestDashboardCleanProgressBar(t *testing.T) {
	snap := cleaner.CleanSnapshot{TotalFiles: 2000, Files: 1500, TotalBytes: 2048, Bytes: 1024, Failed: 2, Current: "/tmp/cache"}
	stopped := 0
	s := appui.Dashboard{Language: appui.English, Cleaning: true, CleanProgress: &snap, Stop: func() { stopped++ }}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderPage(c, appui.Junk, appui.DashboardActions{}, func() {}) }, 1280, 880)
	for _, label := range []string{"Deleting permanently", "1,500 / 2,000 files", "2 failed", "/tmp/cache", "Stop"} {
		if !tt.HasText(label) {
			t.Fatalf("missing %q: %v", label, tt.Texts())
		}
	}
	if err := tt.Click("Stop"); err != nil {
		t.Fatal(err)
	}
	if stopped != 1 {
		t.Fatal("stop did not dispatch")
	}
	snap.Cancelled = true
	s.Language = appui.Chinese
	tt.Frame()
	if !tt.HasText("正在停止…") || !tt.HasText("1,500 / 2,000 个文件") || !tt.HasText("失败 2") {
		t.Fatalf("cancelled copy: %v", tt.Texts())
	}
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	if stopped != 1 {
		t.Fatal("cancelled bar dispatched another stop")
	}
	s.Cleaning = false
	tt.Frame()
	if tt.HasText("正在停止…") {
		t.Fatal("idle shell still showed the clean bar")
	}
}

func TestDashboardLanguageAndPermissionFacts(t *testing.T) {
	s := appui.Dashboard{Scanned: true, HasJunk: true, Categories: 3, Cleanable: "1.25 GB", Freed: "0 B", MacOS: true}
	opened := 0
	actions := appui.DashboardActions{
		SetLanguage:     func(l appui.Language) { s.Language = l },
		OpenPermissions: func() { opened++ },
	}
	tt := ui.NewTester(func(c *ui.Context) { s.Render(c, actions) }, 1280, 880)
	if !tt.HasText("已在 3 个类别中发现 1.25 GB 可清理内容。") {
		t.Fatal("missing Chinese scan result")
	}
	if err := tt.Click("English"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Found 1.25 GB cleanable items across 3 categories.") || tt.HasText("查看详情并清理") {
		t.Fatal("language switch must translate results without changing their values")
	}
	if err := tt.Click("Limited Access (Configure)"); err != nil {
		t.Fatal(err)
	}
	if opened != 1 {
		t.Fatal("limited macOS access must open permission configuration")
	}
	s.FullDiskAccess = true
	tt.Frame()
	if err := tt.Click("Full Disk Access"); err != nil {
		t.Fatal(err)
	}
	s.MacOS, s.Elevated = false, false
	tt.Frame()
	if !tt.HasText("Standard user") || tt.HasText("Full Disk Access") {
		t.Fatal("Windows permission badge must reflect elevation, not macOS permissions")
	}
	s.Elevated = true
	tt.Frame()
	if err := tt.Click("Administrator"); err != nil {
		t.Fatal(err)
	}
	if opened != 1 {
		t.Fatal("granted or Windows badges must not open macOS permissions")
	}
}

func TestDashboardStatusHeaderRouting(t *testing.T) {
	for _, tc := range []struct {
		language                          appui.Language
		hardware, processes, live, paused string
	}{
		{appui.English, "Hardware", "Processes", "Live", "Paused"},
		{appui.Chinese, "硬件概览", "进程管理", "实时监测", "已暂停"},
	} {
		s := appui.Dashboard{Language: tc.language, ProcessCount: 1234}
		scans := 0
		a := appui.DashboardActions{SetStatusTab: func(tab appui.StatusTab) { s.StatusTab = tab }, ToggleMonitoring: func() { s.MonitoringPaused = !s.MonitoringPaused }, Scan: func() { scans++ }}
		tt := ui.NewTester(func(c *ui.Context) { s.RenderPage(c, appui.Status, a, func() { ui.Text(c, "sample body") }) }, 1280, 880)
		if !tt.HasText("1,234") || tt.HasText("Rescan") || tt.HasText("重新扫描") {
			t.Fatal("status header lost count or acquired scan control")
		}
		if err := tt.Click(tc.processes); err != nil {
			t.Fatal(err)
		}
		if s.StatusTab != appui.StatusProcesses {
			t.Fatal("process tab not dispatched")
		}
		if err := tt.Click(tc.live); err != nil {
			t.Fatal(err)
		}
		if !s.MonitoringPaused || !tt.HasText(tc.paused) || !tt.HasText("sample body") {
			t.Fatal("pause lost sampled content or status")
		}
		if err := tt.Click(tc.paused); err != nil {
			t.Fatal(err)
		}
		if s.MonitoringPaused || !tt.HasText(tc.live) {
			t.Fatal("resume not dispatched")
		}
		if err := tt.Click(tc.hardware); err != nil {
			t.Fatal(err)
		}
		if s.StatusTab != appui.StatusHardware || scans != 0 {
			t.Fatal("tab/pause action dispatched scanning")
		}
	}
}

// 侧栏底部是常驻的设置区（语言、版本都在这里）——与 Rust 参照一致，就这三行：
// 已释放空间、界面语言、版本号。Rust 的 `auto_check_updates` 只有持久化与读取，
// 全仓库没有任何 UI 写入点，所以这里也不该长出第四个控件：它会把 190px 宽的
// 底栏挤成截图里那样，语言胶囊被压到和标签重叠、版本号被顶出可视区。
func TestSidebarSettingsAreaMatchesTheRustReference(t *testing.T) {
	s := appui.Dashboard{Language: appui.English, Version: "v0.0.16", Freed: "0 B"}
	tt := ui.NewTester(func(c *ui.Context) { s.Render(c, appui.DashboardActions{}) }, 1280, 800)
	if tt.HasText("Check for updates automatically") || tt.HasText("自动检查更新") {
		t.Fatalf("settings area grew a fourth control: %v", tt.Texts())
	}
	for _, want := range []string{"Language", "v0.0.16"} {
		if !tt.HasText(want) {
			t.Fatalf("settings area lost %q: %v", want, tt.Texts())
		}
	}
}

func TestDashboardLocalizedStatusFollowsLanguageSwitch(t *testing.T) {
	s := appui.Dashboard{Language: appui.English, StatusText: "Disk analysis complete", StatusZh: "磁盘分析完成", StatusEn: "Disk analysis complete"}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderPage(c, appui.Overview, appui.DashboardActions{}, func() {}) }, 1280, 880)
	if !tt.HasText("Disk analysis complete") || tt.HasText("磁盘分析完成") {
		t.Fatalf("english status: %v", tt.Texts())
	}
	s.Language = appui.Chinese
	tt.Frame()
	if !tt.HasText("磁盘分析完成") || tt.HasText("Disk analysis complete") {
		t.Fatalf("chinese status did not retranslate: %v", tt.Texts())
	}
	s.StatusText = "permission denied"
	tt.Frame()
	if !tt.HasText("permission denied") {
		t.Fatalf("unlocalized status was hidden by stale translation pair: %v", tt.Texts())
	}
}
