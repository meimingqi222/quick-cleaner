package ui

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func appsPageFixture() AppsPage {
	return AppsPage{Language: English, TotalSize: "2 GB", FilteredSize: "2 GB", StaleCount: 1, Sort: residuals.DefaultAppSortState(),
		Apps: []AppsPageApp{{ID: "alpha", Name: "Alpha", Version: "1.2", Publisher: "Acme", LastUsed: "2026-10-20", InstalledDate: "2026-09-01", Size: "2 GB", CanUninstall: true, HasLocation: true}}, View: []int{0}}
}

func TestAppsPageControlsAndSnapshot(t *testing.T) {
	s := appsPageFixture()
	original := s.Apps[0]
	uninstalls, residualScans := 0, 0
	a := AppsPageActions{
		RequestUninstall: func(id string) {
			if id != "alpha" {
				t.Fatal(id)
			}
			uninstalls++
		},
		ScanResiduals: func(id string) {
			if id != "alpha" {
				t.Fatal(id)
			}
			residualScans++
		},
		SetPreset:             func(p residuals.AppFilterPreset) { s.Preset = p; s.View = nil },
		SortBy:                func(col residuals.AppSortColumn) { s.Sort.Toggle(col) },
		SetSearch:             func(q string) { s.Search = q },
		SetTab:                func(tab AppsPageTab) { s.Tab = tab },
		RenderDevEnvironments: func(c *ui.Context) { ui.Text(c, "parent dev page") },
	}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, a) }, 1280, 800)
	for _, label := range []string{"Applications Manager", "Alpha", "v1.2", "Acme", "Last Used", "Total Size: 2 GB"} {
		if !tt.HasText(label) {
			t.Fatalf("missing %q: %v", label, tt.Texts())
		}
	}
	for _, label := range []string{"Uninstall", "Force Clean", "Publisher"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if uninstalls != 1 || residualScans != 1 || s.Sort.Column != residuals.AppSortPublisher {
		t.Fatalf("callbacks: %d %d %+v", uninstalls, residualScans, s.Sort)
	}
	if err := tt.Click("Search apps by name or publisher…"); err != nil {
		t.Fatal(err)
	}
	tt.Type("编辑")
	if s.Search != "编辑" {
		t.Fatalf("search = %q", s.Search)
	}
	tt.Key(0, ui.KeyBackspace)
	if s.Search != "编" {
		t.Fatalf("native backspace = %q", s.Search)
	}
	if err := tt.Click("×"); err != nil {
		t.Fatal(err)
	}
	if s.Search != "" {
		t.Fatalf("clear = %q", s.Search)
	}
	if err := tt.Click("Large Apps (>500MB)"); err != nil {
		t.Fatal(err)
	}
	if s.Preset != residuals.AppFilterLarge || !tt.HasText("No matching applications found") || tt.HasText("Alpha") {
		t.Fatal("parent filter view not reflected")
	}
	if err := tt.Click("Dev Environments"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("parent dev page") || tt.HasText("Total Estimated Size") {
		t.Fatal("developer page not delegated")
	}
	if s.Apps[0] != original {
		t.Fatal("render mutated inventory")
	}
}

func TestAppsPageBusyAndNativeCapabilities(t *testing.T) {
	for _, state := range []string{"idle", "residual", "cleaning", "verifying", "incapable", "portable", "mac"} {
		t.Run(state, func(t *testing.T) {
			s := appsPageFixture()
			s.ResidualScanning = state == "residual"
			s.Cleaning = state == "cleaning"
			s.Uninstalling = state == "verifying"
			s.UninstallPhase = AppsPageVerifying
			s.MacOS = state == "mac"
			s.Apps[0].CanUninstall = state != "incapable" && state != "portable"
			s.Apps[0].Discovered = state == "portable"
			u, r := 0, 0
			a := AppsPageActions{RequestUninstall: func(string) { u++ }, ScanResiduals: func(string) { r++ }}
			tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, a) }, 1280, 800)
			if state == "verifying" {
				// Rust 在卸载进行中把整个应用视图换成卸载页（render_uninstall_progress），
				// 阶段文案在，列表、标签页与统计卡片都不能还画在底下。
				for _, label := range []string{"Verifying the uninstall result", "Analyze associated files", "Remove application", "Verify remaining files", "Keep QuickCleaner open until the uninstall completes"} {
					if !tt.HasText(label) {
						t.Fatalf("missing uninstall stage %q: %v", label, tt.Texts())
					}
				}
				for _, gone := range []string{"Force Clean", "Total Estimated Size", "Dev Environments"} {
					if tt.HasText(gone) {
						t.Fatalf("apps page still painted behind the uninstall page: %q", gone)
					}
				}
				return
			}
			if err := tt.Click("Uninstall"); err != nil {
				t.Fatal(err)
			}
			want := 0
			if state == "idle" || state == "mac" {
				want = 1
			}
			if u != want {
				t.Fatalf("uninstall count=%d want=%d", u, want)
			}
			if s.MacOS {
				if tt.HasText("Force Clean") || !tt.HasText("App Leftovers") {
					t.Fatal("mac platform distinction lost")
				}
				return
			}
			label := "Force Clean"
			if state == "portable" {
				label = "Remove files"
				if !tt.HasText("Unregistered · No official uninstaller") {
					t.Fatal("missing portable evidence label")
				}
			}
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
			want = 1
			if s.busy() {
				want = 0
			}
			if r != want {
				t.Fatalf("residual count=%d want=%d", r, want)
			}
		})
	}
}

func TestAppsPageContextMenu(t *testing.T) {
	s := appsPageFixture()
	var calls []string
	a := AppsPageActions{OpenLocation: func(id string) { calls = append(calls, "open:"+id) }, CopyInstallPath: func(id string) { calls = append(calls, "copy:"+id) }, RequestUninstall: func(id string) { calls = append(calls, "uninstall:"+id) }, ScanResiduals: func(id string) { calls = append(calls, "scan:"+id) }}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, a) }, 1280, 800)
	for _, label := range []string{"Open Install Location", "Copy Install Path", "Standard Uninstall", "Force Residual Clean"} {
		if err := tt.RightClick("Alpha"); err != nil {
			t.Fatal(err)
		}
		if err := tt.ChooseMenuItem(label); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(calls, []string{"open:alpha", "copy:alpha", "uninstall:alpha", "scan:alpha"}) {
		t.Fatal(calls)
	}
	s.ResidualScanning = true
	tt.Frame()
	if err := tt.Click("···"); err != nil {
		t.Fatal(err)
	}
	_ = tt.ChooseMenuItem("Standard Uninstall")
	if len(calls) != 4 {
		t.Fatal("busy menu dispatched uninstall")
	}
}

func TestAppsPageResidualReviewAndActionBar(t *testing.T) {
	s := appsPageFixture()
	s.ResidualsOpen = true
	s.ResidualAppName = "Alpha"
	s.ResidualSize = "12 MB"
	s.SelectedSize = "12 MB"
	s.Residuals = []AppsPageResidual{{ID: "cache", Path: "/Users/test/Cache/Alpha", Size: "12 MB", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualDirectory, Selected: true}}
	clean, closed, recommended, all, clear := 0, 0, 0, 0, 0
	a := AppsPageActions{CleanSelectedResiduals: func() { clean++ }, CloseResiduals: func() { closed++ }, SelectRecommended: func() { recommended++ }, SelectAllResiduals: func() { all++ }, ClearResidualSelection: func() { clear++ }, SetResidualSelected: func(id string, on bool) {
		if id != "cache" {
			t.Fatal(id)
		}
		s.Residuals[0].Selected = on
	}}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, a) }, 1280, 800)
	for _, label := range []string{"Residual items for \"Alpha\": 1", "Certain", "Cache directory", "Directory", "/Users/test/Cache/Alpha"} {
		if !tt.HasText(label) {
			t.Fatalf("missing residual %q", label)
		}
	}
	for _, label := range []string{"Recommended", "Select All", "Clear Selection", "Clean Selected (1) · Free 12 MB"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if clean != 1 || recommended != 1 || all != 1 || clear != 1 {
		t.Fatalf("actions=%d %d %d %d", clean, recommended, all, clear)
	}
	if err := tt.Click(s.Residuals[0].Path); err != nil {
		t.Fatal(err)
	}
	if s.Residuals[0].Selected {
		t.Fatal("checkbox did not dispatch snapshot selection")
	}
	if err := tt.Click("Clean Selected (0) · Free 12 MB"); err != nil {
		t.Fatal(err)
	}
	if clean != 1 {
		t.Fatal("empty selection dispatched cleanup")
	}
	s.Residuals[0].Selected = true
	s.Cleaning = true
	tt.Frame()
	if err := tt.Click("Clean Selected (1) · Free 12 MB"); err != nil {
		t.Fatal(err)
	}
	if clean != 1 {
		t.Fatal("busy cleanup dispatched again")
	}
	s.Cleaning = false
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if closed != 1 {
		t.Fatalf("dismissal callbacks=%d", closed)
	}
}

func TestAppsPageBilingualOffscreenLayout(t *testing.T) {
	for _, l := range []Language{Chinese, English} {
		s := appsPageFixture()
		s.Language = l
		tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800)
		copy := appsPageStrings(l)
		for _, label := range []string{copy.heading, copy.stats[0], copy.stats[1], copy.stats[2], "Alpha", fmt.Sprintf(copy.size, "2 GB")} {
			r, ok := tt.Find(label)
			if !ok || r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.X+r.W > 1280 || r.Y+r.H > 800 {
				t.Fatalf("%q outside body: %+v %v", label, r, ok)
			}
		}
		if l == English {
			for _, s := range tt.Texts() {
				for _, r := range s {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("Chinese leaked into English: %s", s)
					}
				}
			}
		}
		image := ui.Render(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800, 1)
		if image.Bounds().Dx() != 1280 || image.Bounds().Dy() != 800 {
			t.Fatal(image.Bounds())
		}
		if image.RGBAAt(1, 1).A == 0 {
			t.Fatal("offscreen body not painted")
		}
		if strings.Contains(fmt.Sprintf(copy.residualTitle, 3, "Alpha"), "%!") {
			t.Fatal("invalid bilingual residual format")
		}
	}
}

func TestAppsRowsStayVisibleInsideShell(t *testing.T) {
	s := appsPageFixture()
	s.Language = Chinese
	dash := Dashboard{Language: Chinese, Version: "v0.0.16", Freed: "0 B"}
	tt := ui.NewTester(func(c *ui.Context) {
		dash.RenderPage(c, Apps, DashboardActions{}, func() {
			s.RenderContent(c, AppsPageActions{})
		})
	}, 1280, 880)
	for _, label := range []string{"软件全生命周期管理", "Alpha", "v1.2"} {
		r, ok := tt.Find(label)
		if !ok || r.W <= 0 || r.H <= 0 || r.Y < 0 || r.Y+r.H > 880 {
			t.Fatalf("%q not visible: ok=%v %+v", label, ok, r)
		}
	}
}

func TestAppsPageKeepsRowsWhileMeasuring(t *testing.T) {
	s := appsPageFixture()
	s.Scanning = true
	uninstalls := 0
	tt := ui.NewTester(func(c *ui.Context) {
		s.RenderContent(c, AppsPageActions{RequestUninstall: func(string) { uninstalls++ }})
	}, 1280, 800)
	if !tt.HasText("Alpha") || tt.HasText("Scanning installed applications…") {
		t.Fatalf("measurement hid the rows: %v", tt.Texts())
	}
	if err := tt.Click("Uninstall"); err != nil {
		t.Fatal(err)
	}
	if uninstalls != 0 {
		t.Fatal("uninstall ran while sizes were still being measured")
	}
	s.Apps, s.View = nil, nil
	tt.Frame()
	if !tt.HasText("Scanning installed applications…") || tt.HasText("Alpha") {
		t.Fatal("empty scan lost its loading state")
	}
}

func TestAppsPageVirtualRowsAndStableActions(t *testing.T) {
	s := appsPageFixture()
	s.Apps, s.View = nil, nil
	for i := 0; i < 500; i++ {
		s.Apps = append(s.Apps, AppsPageApp{ID: fmt.Sprint(i), Name: fmt.Sprintf("Application %03d", i), CanUninstall: true})
		s.View = append(s.View, i)
	}
	var target string
	tt := ui.NewTester(func(c *ui.Context) {
		s.RenderContent(c, AppsPageActions{RequestUninstall: func(id string) { target = id }})
	}, 1280, 800)
	if tt.HasText("Application 499") {
		t.Fatal("offscreen row constructed instead of virtualized")
	}
	if err := tt.Click("Uninstall"); err != nil {
		t.Fatal(err)
	}
	if target != "0" {
		t.Fatal(target)
	}
	s.View = []int{499}
	tt.Frame()
	if err := tt.Click("Uninstall"); err != nil {
		t.Fatal(err)
	}
	if target != "499" || !tt.HasText("Application 499") {
		t.Fatalf("stale action after inventory projection: %s", target)
	}
}

func TestAppsPageManualAndOrphanReview(t *testing.T) {
	for _, l := range []Language{Chinese, English} {
		s := appsPageFixture()
		s.Language = l
		s.ResidualsOpen = true
		s.OrphanLeftovers = true
		s.SelectedSize = "0 B"
		s.Notice = core.NewText("需重启后由系统清除", "Requires restart; the system will remove it")
		s.Residuals = []AppsPageResidual{{ID: "extension", Path: "com.example.extension", Kind: residuals.ResidualSystemExtension, Source: residuals.ResidualExtensionSource, Manual: true, Selected: true}}
		opened, cleaned := 0, 0
		tt := ui.NewTester(func(c *ui.Context) {
			s.RenderContent(c, AppsPageActions{OpenSystemExtensionSettings: func() { opened++ }, CleanSelectedResiduals: func() { cleaned++ }})
		}, 1280, 800)
		copy := appsPageStrings(l)
		for _, label := range []string{fmt.Sprintf(copy.orphanTitle, 1), copy.extensionTitle, s.Notice.Get(l)} {
			if !tt.HasText(label) {
				t.Fatalf("missing %q", label)
			}
		}
		if err := tt.Click(copy.extensionOpen); err != nil {
			t.Fatal(err)
		}
		if err := tt.Click(fmt.Sprintf(copy.clean, 0, "0 B")); err != nil {
			t.Fatal(err)
		}
		if opened != 1 || cleaned != 0 {
			t.Fatal("manual system extension offered as destructive cleanup")
		}
		manual := AppsPageApp{Name: "Example", ManualUninstall: true}
		if !strings.Contains(manual.UninstallGuidance(l), "Example") {
			t.Fatal("manual guidance lost app identity")
		}
		manual.ManualUninstall = false
		manual.UninstallDeletesData = true
		if manual.UninstallGuidance(l) != copy.dataWarning {
			t.Fatal("official data warning lost")
		}
	}
}

func TestAppsPageManualUninstallShowsGuideButton(t *testing.T) {
	for _, l := range []Language{Chinese, English} {
		copy := appsPageStrings(l)
		var clicked string
		s := AppsPage{
			Language: l,
			MacOS:    true,
			Apps: []AppsPageApp{
				{ID: "manual.app", Name: "ManualApp", CanUninstall: true, ManualUninstall: true},
				{ID: "normal.app", Name: "NormalApp", CanUninstall: true},
			},
			View: []int{0, 1},
		}
		tt := ui.NewTester(func(c *ui.Context) {
			s.RenderContent(c, AppsPageActions{RequestUninstall: func(id string) { clicked = id }})
		}, 1280, 800)
		if !tt.HasText(copy.manualBtn) || !tt.HasText(copy.uninstall) {
			t.Fatalf("expected both guide and uninstall buttons: %v", tt.Texts())
		}
		if err := tt.Click(copy.manualBtn); err != nil {
			t.Fatal(err)
		}
		if clicked != "manual.app" {
			t.Fatalf("clicking manual guide routed to %q, want manual.app", clicked)
		}
	}
}

func TestAppsPageOccupancyBannerStates(t *testing.T) {
	long := strings.Repeat("p", 90)
	for _, tc := range []struct {
		lang   Language
		occ    residuals.ResidualOccupancy
		want   []string
		absent []string
	}{
		{English, residuals.ResidualOccupancy{}, nil, []string{"Background processes are still running", "Launch-at-login items are still registered"}},
		{English, residuals.ResidualOccupancy{Processes: []string{long, "beta", "gamma", "delta"}, LaunchdLabels: []string{"com.a", "com.b", "com.c", "com.d"}}, []string{
			"Background processes are still running — database residue will fail to delete",
			"· " + strings.Repeat("p", 78),
			"· beta",
			"· gamma",
			"· Still registered with launchd (may start at login): com.a, com.b, com.c",
			"…and 2 more",
			"Quit the app completely (menu bar and background agents included), then clean again",
		}, []string{"Launch-at-login items are still registered", "· delta", "com.d"}},
		{Chinese, residuals.ResidualOccupancy{LaunchdLabels: []string{"com.only"}}, []string{
			"该应用仍登记着开机自启项（当前未在运行），残留清理后可能随登录回归",
			"· launchd 仍有登记（可能开机自启）：com.only",
			"退出应用不会移除开机自启项：到「系统设置 → 通用 → 登录项」里把它移除，再重新清理",
		}, []string{"该应用的后台仍在运行", "…以及另外"}},
	} {
		s := appsPageFixture()
		s.Language = tc.lang
		s.ResidualsOpen = true
		s.Occupancy = tc.occ
		s.Residuals = []AppsPageResidual{{ID: "cache", Path: "/tmp/Alpha", Size: "1 B", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualDirectory}}
		tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800)
		for _, label := range tc.want {
			if !tt.HasText(label) {
				t.Fatalf("%v missing %q", tc.lang, label)
			}
		}
		for _, label := range tc.absent {
			if tt.HasText(label) {
				t.Fatalf("%v unexpectedly showed %q", tc.lang, label)
			}
		}
	}
}

func TestResidualReviewKeepsActionsInsideDialog(t *testing.T) {
	s := appsPageFixture()
	s.Language = Chinese
	s.ResidualsOpen = true
	s.ResidualAppName = "Visual Studio Code"
	s.ResidualSize = "1.10 GB"
	s.SelectedSize = "3.6 MB"
	s.Occupancy = residuals.ResidualOccupancy{
		Processes: []string{
			"92678 /Applications/Visual Studio Code.app/Contents/MacOS/Code",
			"92897 /Applications/Visual Studio Code.app/Contents/Frameworks/Electron Framework",
		},
		LaunchdLabels: []string{"com.microsoft.VSCode.ShipIt", "application.com.microsoft.VSCode.331227765.331227771"},
	}
	s.ResidualNotice = core.NewText("勾选的项目在删除前会再确认一次：应用确实已卸载、文件没有被替换、当前没被占用；任一项不通过就整批不删。", "")
	for i := 0; i < 12; i++ {
		s.Residuals = append(s.Residuals, AppsPageResidual{
			ID: fmt.Sprint(i), Path: fmt.Sprintf("/Users/yuqiang/Library/HTTPStorages/com.microsoft.VSCode.helper-%d", i),
			Size: "631 KB", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualDirectory, Selected: true,
		})
	}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800)
	cleanLabel := fmt.Sprintf(appsPageStrings(Chinese).clean, 12, s.SelectedSize)
	clean, ok := tt.Access(cleanLabel)
	if !ok {
		t.Fatalf("missing clean action %q", cleanLabel)
	}
	var dialog ui.Rect
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleDialog {
			dialog = info.Bounds
			break
		}
	}
	if dialog == (ui.Rect{}) {
		t.Fatal("missing residual dialog accessibility node")
	}
	if bottom := clean.Bounds.Y + clean.Bounds.H; bottom > dialog.Y+dialog.H {
		t.Fatalf("clean action bottom %.0f escapes dialog bottom %.0f (action %+v dialog %+v)", bottom, dialog.Y+dialog.H, clean.Bounds, dialog)
	}
}

func TestAppsPageShellSizedBody(t *testing.T) {
	for _, l := range []Language{Chinese, English} {
		s := appsPageFixture()
		s.Language = l
		tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1090, 720)
		copy := appsPageStrings(l)
		for _, label := range []string{copy.search, copy.uninstall, copy.force, "···", copy.desktop, copy.dev, fmt.Sprintf(copy.size, "2 GB")} {
			r, ok := tt.Find(label)
			if !ok || r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || r.X+r.W > 1090 || r.Y+r.H > 720 {
				t.Fatalf("%q outside shell-sized body: %+v", label, r)
			}
		}
	}
}

// Column titles were bordered, centred buttons that did not line up with the
// cells below them.
func TestAppsTableHeadersAlignWithTheirCells(t *testing.T) {
	s := appsPageFixture()
	s.Apps[0].Size = "123.4 MB"
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1440, 900)
	find := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q: %v", label, tt.Texts())
		}
		return r
	}
	publisher, acme := find("Publisher"), find("Acme")
	if d := publisher.X - acme.X; d > 8 || d < -8 {
		t.Fatalf("Publisher title starts %.0fpx from its cells", d)
	}
	size, value := find("Size ▼"), find("123.4 MB")
	if d := (size.X + size.W) - (value.X + value.W); d > 8 || d < -8 {
		t.Fatalf("Size title ends %.0fpx from its cells", d)
	}
}

// 面板说明属于面板：面板关着的时候不能画在页面正文里（那会变成一条没有上下文的横幅）。
func TestResidualNoticeStaysInThePanel(t *testing.T) {
	const text = "Each selected item is checked again before deletion."
	s := appsPageFixture()
	s.ResidualNotice = core.NewText("勾选的项目在删除前会再确认一次。", text)
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800)
	if tt.HasText(text) {
		t.Fatalf("panel explanation painted on the page body: %v", tt.Texts())
	}
	s.ResidualsOpen = true
	s.Residuals = []AppsPageResidual{{ID: "cache", Path: "p", Size: "1 MB", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualDirectory, Selected: true}}
	tt.Frame()
	if !tt.HasText(text) {
		t.Fatalf("panel lost its explanation: %v", tt.Texts())
	}
}

// 常驻说明不是警告：它每个面板都在、内容固定，用橙色 caution 底色画出来就变成
// 一条要用户处理的提示——三个「确定」项目上方挂着两条橙色横幅，看起来像有三件
// 事没解决。Rust 参照的面板只在占用、系统扩展这类真需要提示时才出现橙色横幅。
func TestResidualGuaranteeIsNotDrawnAsAWarning(t *testing.T) {
	s := appsPageFixture()
	s.ResidualsOpen = true
	s.Residuals = []AppsPageResidual{
		{ID: "a", Path: "/tmp/a", Size: "4 KB", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualFile, Selected: true},
		{ID: "b", Path: "/tmp/b", Size: "1 MB", Confidence: residuals.Certain, Source: residuals.ResidualCacheDir, Kind: residuals.ResidualDirectory, Selected: true},
	}
	guarantee := "Before deleting, each selected item is checked again."
	s.ResidualNotice = core.NewText("勾选的项目在删除前会再确认一次。", guarantee)
	s.Notice = core.NewText("", "")
	s.Occupancy = residuals.ResidualOccupancy{}
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1280, 800)
	rect, found := tt.Find(guarantee)
	if !found {
		t.Fatalf("review lost its guarantee: %v", tt.Texts())
	}
	// 灰色小字排在列表之后；警示横幅会被列表上方那一排占据。
	list, _ := tt.Find("/tmp/a")
	if rect.Y <= list.Y {
		t.Fatalf("guarantee is drawn above the list as a banner: y=%.0f list=%.0f", rect.Y, list.Y)
	}
}

func TestAppsPageMinimumWidthKeepsNameColumnLegible(t *testing.T) {
	s := appsPageFixture()
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1000, 700)
	if !tt.HasText("Alpha") || !tt.HasText("1 apps") {
		t.Fatalf("minimum-width apps page compressed primary content away: %v", tt.Texts())
	}
	if tt.HasText("Install Date") {
		t.Fatalf("minimum-width table should drop lower-priority columns instead of crushing the name: %v", tt.Texts())
	}
}

func TestAppsColumnIndicesCompactAtMinimumWidth(t *testing.T) {
	got := appsColumnIndices(1000)
	want := []int{0, 1, 4}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compact columns=%v want %v", got, want)
	}
}

func TestAppsSearchInputStaysInsideMinimumWidth(t *testing.T) {
	s := appsPageFixture()
	tt := ui.NewTester(func(c *ui.Context) { s.RenderContent(c, AppsPageActions{}) }, 1000, 700)
	r, ok := tt.Find("Search apps by name or publisher…")
	if !ok {
		t.Fatalf("search input missing: %v", tt.Texts())
	}
	if r.X < 0 || r.X+r.W > 1000 {
		t.Fatalf("search input clipped at minimum width: %+v", r)
	}
}

func TestAppsSearchWidthCompactsBelowElevenHundred(t *testing.T) {
	if got := appsSearchWidth(1000); got != 140 {
		t.Fatalf("compact search width=%v want 140", got)
	}
	if got := appsSearchWidth(1280); got != 240 {
		t.Fatalf("wide search width=%v want 240", got)
	}
}
