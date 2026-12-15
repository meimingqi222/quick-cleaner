package app

import (
	"context"
	"fmt"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

// 从废纸篓恢复安装后，残留的托盘行和打开的复核都要撤下：再提示清理一个
// 仍装着的应用，会诱导用户删掉活跃应用的数据。
func TestReinstalledAppWithdrawsLeftoverRowAndReview(t *testing.T) {
	r, q := testRoot(t)
	app := residuals.InstalledApp{ID: "com.coteditor.CotEditor", Name: "CotEditor"}
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: "p"}, residuals.ResidualCacheDir)
	r.trashLeftovers = []trayLeftover{
		{id: "com.coteditor.coteditor", app: app, result: residuals.ResidualScanResult{AppName: "CotEditor", Items: []residuals.ResidualItem{item}}},
		{id: "orphans", app: residuals.InstalledApp{Name: "Uninstalled leftovers"}, result: residuals.ResidualScanResult{Items: []residuals.ResidualItem{item}}},
	}
	r.trashSeen["com.coteditor.coteditor"] = true
	r.trashSeen["orphans"] = true
	r.showResiduals(residuals.ResidualScanResult{AppName: "CotEditor", Items: []residuals.ResidualItem{item}}, &app)
	cur := map[string]platform.TrashedApp{
		"com.coteditor.coteditor": {ID: "com.coteditor.coteditor", Name: "CotEditor", Path: "/Applications/CotEditor.app"},
	}
	r.withdrawReinstalled(cur)
	if r.trashSeen["com.coteditor.coteditor"] {
		t.Fatal("restored app still marked as reported")
	}
	if !r.trashSeen["orphans"] {
		t.Fatal("unrelated report lost its guard")
	}
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 1 || r.trashLeftovers[0].id != "orphans" {
		t.Fatalf("leftover rows after restore: %+v", r.trashLeftovers)
	}
	if r.apps.ResidualsOpen {
		t.Fatal("review of a reinstalled app stayed open")
	}
}

// 检测到卸载先挂出一行「扫描中」，扫描完成再替换成残留清单：提示不再
// 等文件遍历，用户几乎立刻看到反馈。
func TestUninstallReportSurfacesPendingRowThenFillsIt(t *testing.T) {
	r, q := testRoot(t)
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: "p"}, residuals.ResidualCacheDir)
	r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return residuals.ResidualScanResult{AppName: "CotEditor", Items: []residuals.ResidualItem{item}}, nil
	}
	r.bundleStillInstalled = func(context.Context, string) (bool, bool) { return false, true }
	r.reportUninstalled(platform.TrashedApp{ID: "com.coteditor.coteditor", Name: "CotEditor", Path: "/.Trash/CotEditor.app"}, true)
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 1 || !r.trashLeftovers[0].pending || r.trashLeftovers[0].id != "com.coteditor.coteditor" {
		t.Fatalf("pending row missing: %+v", r.trashLeftovers)
	}
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 1 || r.trashLeftovers[0].pending || len(r.trashLeftovers[0].result.Items) != 1 {
		t.Fatalf("resolved row wrong: %+v", r.trashLeftovers)
	}
}

// 扫不到残留的 pending 行要撤掉，不留空壳。
func TestUninstallReportDropsPendingRowWithoutLeftovers(t *testing.T) {
	r, q := testRoot(t)
	r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		return residuals.ResidualScanResult{}, nil
	}
	r.bundleStillInstalled = func(context.Context, string) (bool, bool) { return false, true }
	r.reportUninstalled(platform.TrashedApp{ID: "com.example.gone", Name: "Gone", Path: "/.Trash/Gone.app"}, true)
	dispatchNext(t, q)
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 0 {
		t.Fatalf("empty report kept a row: %+v", r.trashLeftovers)
	}
}

// 被拖进废纸篓的 bundle 仍带着内嵌 helper 的 bundle ID；只有把这些 ID 喂给
// 残留扫描，HealthMonitor 这类后台服务的数据目录才算确定归属、进入默认
// 选择。丢了 InstallLocation 的扫描只能按厂商前缀把它们标成「需确认」，
// 全部不预选，清理按钮灰掉。
func TestUninstallReportFeedsTrashedBundleLocationToScan(t *testing.T) {
	r, q := testRoot(t)
	var scanned residuals.InstalledApp
	r.scanAppResiduals = func(_ context.Context, a residuals.InstalledApp) (residuals.ResidualScanResult, error) {
		scanned = a
		return residuals.ResidualScanResult{}, nil
	}
	r.bundleStillInstalled = func(context.Context, string) (bool, bool) { return false, true }
	r.reportUninstalled(platform.TrashedApp{ID: "com.macpaw.cleanmymac5", Name: "CleanMyMac", Path: "/.Trash/CleanMyMac.app"}, true)
	dispatchNext(t, q)
	dispatchNext(t, q)
	if scanned.InstallLocation == nil || *scanned.InstallLocation != "/.Trash/CleanMyMac.app" {
		t.Fatalf("scan lost the trashed bundle location: %+v", scanned)
	}
}

// 另一个应用的复核不能跟着被误关。
func TestReinstalledAppLeavesOtherReviewOpen(t *testing.T) {
	r, q := testRoot(t)
	other := residuals.InstalledApp{ID: "com.example.Other", Name: "Other"}
	item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: "p"}, residuals.ResidualCacheDir)
	r.trashLeftovers = []trayLeftover{{id: "com.coteditor.coteditor", app: other, result: residuals.ResidualScanResult{Items: []residuals.ResidualItem{item}}}}
	r.trashSeen["com.coteditor.coteditor"] = true
	r.showResiduals(residuals.ResidualScanResult{AppName: "Other", Items: []residuals.ResidualItem{item}}, &other)
	cur := map[string]platform.TrashedApp{
		"com.coteditor.coteditor": {ID: "com.coteditor.coteditor", Name: "CotEditor", Path: "/Applications/CotEditor.app"},
	}
	r.withdrawReinstalled(cur)
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 0 {
		t.Fatal("row survived the restore")
	}
	if !r.apps.ResidualsOpen {
		t.Fatal("unrelated review was closed")
	}
}

func TestUninstallReportPreservesTrashObservation(t *testing.T) {
	for _, inTrash := range []bool{false, true} {
		t.Run(fmt.Sprint(inTrash), func(t *testing.T) {
			r, q := testRoot(t)
			item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: "p"}, residuals.ResidualCacheDir)
			r.scanAppResiduals = func(context.Context, residuals.InstalledApp) (residuals.ResidualScanResult, error) {
				return residuals.ResidualScanResult{Items: []residuals.ResidualItem{item}}, nil
			}
			r.bundleStillInstalled = func(context.Context, string) (bool, bool) { return false, true }
			r.reportUninstalled(platform.TrashedApp{ID: "com.example.App", Name: "Example"}, inTrash)
			for range 2 {
				dispatchNext(t, q)
				infos := r.trayLeftoverInfos()
				if len(infos) != 1 || infos[0].Orphan || infos[0].InTrash != inTrash {
					t.Fatalf("trash observation lost between pending and resolved rows: %+v", infos)
				}
			}
		})
	}
}
