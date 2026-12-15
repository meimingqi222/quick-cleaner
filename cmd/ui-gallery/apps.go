package main

import (
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
	appui "github.com/meimingqi222/quick-cleaner/internal/ui"
)

func appsFixture(shell appui.Dashboard, details bool) (*appui.AppsPage, appui.AppsPageActions) {
	s := &appui.AppsPage{Language: shell.Language, MacOS: shell.MacOS, Scanning: shell.Scanning,
		Sort: residuals.DefaultAppSortState(), TotalSize: "0 B", FilteredSize: "0 B"}
	var inventory []residuals.InstalledApp
	if shell.HasJunk {
		inventory = []residuals.InstalledApp{
			{ID: "editor", Name: "Example Editor", Publisher: "Example Software", EstimatedSize: 800 << 20, LastUsedRaw: residuals.NowUnixSecs()},
			{ID: "browser", Name: "Example Browser", Publisher: "Example Software", EstimatedSize: 400 << 20, LastUsedRaw: residuals.NowUnixSecs()},
			{ID: "portable", Name: "Portable Tool", Publisher: "Example Tools", EstimatedSize: 42 << 20, Discovery: &residuals.AppDiscovery{}},
		}
		for _, app := range inventory {
			s.Apps = append(s.Apps, appui.AppsPageApp{ID: app.ID, Name: app.Name, Publisher: app.Publisher,
				Version: "1.2.3", Size: core.FmtSize(app.EstimatedSize), InstalledDate: "2026-09-01", LastUsed: "2026-10-20",
				Discovered: app.Discovery != nil, CanUninstall: app.Discovery == nil, HasLocation: true})
		}
	}
	refresh := func() {
		s.View = residuals.FilterAndSortApps(inventory, s.Preset, s.Search, s.Sort)
		var total, filtered uint64
		for _, app := range inventory {
			total += app.EstimatedSize
		}
		for _, i := range s.View {
			filtered += inventory[i].EstimatedSize
		}
		s.TotalSize, s.FilteredSize = core.FmtSize(total), core.FmtSize(filtered)
	}
	refresh()
	if details {
		s.ResidualsOpen, s.ResidualAppName, s.ResidualSize, s.SelectedSize = true, "Example Editor", "24 MB", "0 B"
		s.Residuals = []appui.AppsPageResidual{
			{ID: "cache", Path: `C:\Users\Example\AppData\Local\ExampleEditor\Cache`, Size: "24 MB", Confidence: residuals.Certain, Kind: residuals.ResidualDirectory},
		}
	}
	return s, appui.AppsPageActions{
		SetSearch:      func(q string) { s.Search = q; refresh() },
		SetPreset:      func(p residuals.AppFilterPreset) { s.Preset = p; refresh() },
		SortBy:         func(col residuals.AppSortColumn) { s.Sort.Toggle(col); refresh() },
		CloseResiduals: func() { s.ResidualsOpen = false },
	}
}
