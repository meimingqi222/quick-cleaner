package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	view "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func TestDiskDisposalMatchesBothConfirmationsAndResult(t *testing.T) {
	for _, recycle := range []bool{true, false} {
		for _, batch := range []bool{true, false} {
			t.Run(fmt.Sprintf("recycle=%t/batch=%t", recycle, batch), func(t *testing.T) {
				r, q := testRoot(t)
				r.settings.Language = core.English
				r.settings.DeleteToRecycleBin = recycle
				dir := t.TempDir()
				entries := []diskindex.TreeSnapshotEntry{{Path: dir, IsDir: true}}
				for _, name := range []string{"first.tmp", "second.tmp"} {
					path := filepath.Join(dir, name)
					if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
						t.Fatal(err)
					}
					entries = append(entries, diskindex.TreeSnapshotEntry{Path: path, Size: 1})
				}
				r.tree = diskindex.SizeTreeFromSnapshot(diskindex.VolumeFromMountPoint(dir), entries)
				r.disk.Loaded = true
				r.rebuildDisk()
				r.volumeSpace = func(diskindex.VolumeID) (uint64, uint64, bool) { return 0, 0, false }
				count := 1
				if batch {
					count = 2
				}
				var calls int
				want := cleaner.Permanent
				if recycle {
					want = cleaner.RecycleBin
				}
				r.cleanArbitrary = func(items []core.ArbitraryTarget, mode cleaner.Disposal, p *cleaner.CleanProgress) core.CleanReport {
					calls++
					if mode != want || len(items) != count {
						t.Errorf("mode=%v items=%v", mode, items)
					}
					var report core.CleanReport
					for i, item := range items {
						if item.Identity == nil {
							t.Error("target not frozen")
						}
						if i == 1 {
							report.Record(item.Path, cleaner.CleanSkipped)
							continue
						}
						report.Record(item.Path, cleaner.CleanOK)
						p.Files.Add(1)
						if !recycle {
							p.Bytes.Add(1)
						}
					}
					return report
				}
				confirm := func() {
					t.Helper()
					d := r.confirmation
					title, detail := d.Title.Get(core.English), d.Detail.Get(core.English)
					if !d.Open || calls != 0 {
						t.Fatalf("dialog=%+v calls=%d", d, calls)
					}
					if recycle {
						if d.Kind != view.ConfirmRecycle || !strings.Contains(title, "Recycle Bin") || !strings.Contains(detail, "Recycle Bin") || strings.Contains(detail, "permanent") || strings.Contains(detail, "freeing about") {
							t.Fatalf("recycle: %s / %s", title, detail)
						}
					} else if d.Kind != view.ConfirmDelete || !strings.Contains(title, "permanent") || !strings.Contains(detail, "permanent") {
						t.Fatalf("permanent: %s / %s", title, detail)
					}
					r.resolveConfirmation(d.ID, true)
				}
				a := r.diskActions()
				if batch {
					a.SetViewSelected(true)
					a.RequestDeleteSelected()
					dispatchNext(t, q)
				} else {
					a.RequestDelete(r.disk.Rows[0])
					confirm()
				}
				// The final dialog authorizes the displayed mode, not a later setting.
				r.settings.DeleteToRecycleBin = !recycle
				confirm()
				if r.dashboard.Recycling != recycle {
					t.Fatal("wrong progress mode")
				}
				for r.job != nil {
					dispatchNext(t, q)
				}
				if r.dashboard.Recycling {
					t.Fatal("recycle progress leaked into next job")
				}
				if calls != 1 {
					t.Fatalf("calls=%d", calls)
				}
				if got := r.dashboard.StatusText; recycle && (!strings.Contains(got, "Recycle Bin") || strings.Contains(got, "freed") || r.freed != 0 || (batch && !strings.Contains(got, "skipped"))) {
					t.Fatalf("status=%q freed=%d", got, r.freed)
				}
			})
		}
	}
}
