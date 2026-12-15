package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

// 浮窗把「归属仅靠名称匹配」（Possible → Review）与「清理需要系统授权」
// （Auth）分开表达；「仅选常规」仍然排除所有 Confirm 条目。
func TestTrayLeftoverInfosSeparatesReviewFromAuthorization(t *testing.T) {
	t.Run("flags", func(t *testing.T) {
		r, _ := testRoot(t)
		dir := t.TempDir()
		certain := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: dir}, residuals.ResidualCacheDir)
		possible := residuals.PossibleResidual(residuals.ResidualKind{Type: residuals.ResidualFile, Path: filepath.Join(dir, "gone.plist")}, residuals.ResidualOther).ForBundle("com.gone.App")
		confirmed := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: filepath.Join(dir, "data")}, residuals.ResidualAppSupportDir)
		confirmed.RequiresConfirmation = true
		manual := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualSystemExtension, BundleID: "com.gone.ext"}, residuals.ResidualOther)
		r.trashLeftovers = []trayLeftover{{
			id:       "example",
			app:      residuals.InstalledApp{ID: "example", Name: "Example"},
			result:   residuals.ResidualScanResult{Items: []residuals.ResidualItem{certain, possible, confirmed, manual}},
			selected: map[int]bool{0: true, 1: true, 2: true},
		}}
		infos := r.trayLeftoverInfos()
		if len(infos) != 1 || len(infos[0].Entries) != 4 {
			t.Fatalf("infos=%+v", infos)
		}
		entries := infos[0].Entries
		if entries[0].Confirm || entries[0].Review || entries[0].Auth {
			t.Fatalf("routine item flagged: %+v", entries[0])
		}
		if !entries[1].Confirm || !entries[1].Review || entries[1].Auth {
			t.Fatalf("possible item flags: %+v", entries[1])
		}
		if !entries[2].Confirm || entries[2].Review || entries[2].Auth {
			t.Fatalf("confirmed-data item flags: %+v", entries[2])
		}
		if !entries[3].Manual || entries[3].Auth {
			t.Fatalf("manual item flags: %+v", entries[3])
		}

		r.selectSafeLeftovers("example")
		got := r.trashLeftovers[0].selected
		if !got[0] || got[1] || got[2] {
			t.Fatalf("safe selection kept confirm items: %v", got)
		}
	})

	t.Run("elevated", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("NeedsResidualElevation is macOS-only")
		}
		if os.Geteuid() == 0 {
			t.Skip("root can write anywhere")
		}
		r, _ := testRoot(t)
		protected := t.TempDir()
		if err := os.Chmod(protected, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(protected, 0700) })
		item := residuals.CertainResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: filepath.Join(protected, "data")}, residuals.ResidualCacheDir)
		// Only an exact owner's disposable cache may use privileged unlink.
		// Permissions must never upgrade a recycle-only entry to that mode.
		exact := item.ForBundle("com.example.gone")
		r.trashLeftovers = []trayLeftover{{
			id:     "example",
			app:    residuals.InstalledApp{ID: "example", Name: "Example"},
			result: residuals.ResidualScanResult{Items: []residuals.ResidualItem{exact, item}},
		}}
		infos := r.trayLeftoverInfos()
		if len(infos) != 1 || len(infos[0].Entries) != 2 {
			t.Fatalf("infos=%+v", infos)
		}
		if entries := infos[0].Entries; !entries[0].Auth || entries[1].Auth {
			t.Fatalf("expected authorization only for the exact owner's cache: %+v", entries)
		}
	})
}

func TestTrayLeftoverInfosPreservesUninstallEvidence(t *testing.T) {
	r, _ := testRoot(t)
	r.trashLeftovers = []trayLeftover{
		{id: "orphans", result: residuals.ResidualScanResult{Scope: residuals.ResidualScopeOrphanLeftovers}},
		{id: "removed"},
		{id: "trashed", inTrash: true},
	}
	infos := r.trayLeftoverInfos()
	if len(infos) != 3 || !infos[0].Orphan || infos[0].InTrash || infos[1].Orphan || infos[1].InTrash || infos[2].Orphan || !infos[2].InTrash {
		t.Fatalf("uninstall evidence lost or fabricated: %+v", infos)
	}
}
