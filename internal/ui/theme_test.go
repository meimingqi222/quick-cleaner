package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestThemeScrollbarHasVisibleTrack(t *testing.T) {
	theme := theme()
	if theme.ScrollbarStyle.TrackWidth < 10 || theme.ScrollbarStyle.Track == (ui.Color{}) {
		t.Fatalf("scrollbar must read as a control, not a stray edge line: %+v", theme.ScrollbarStyle)
	}
}
