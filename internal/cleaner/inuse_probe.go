package cleaner

import "github.com/meimingqi222/quick-cleaner/internal/platform"

type SpotCheck uint8

const (
	SpotClear SpotCheck = iota
	SpotBusy
	SpotUnknown
	SpotBudgetExceeded
)

// IsOpen returns (open, known). Unknown evidence must never authorize deletion.
func IsOpen(path string) (bool, bool) { return platform.IsOpen(path) }

func SpotCheckInUse(paths []string) map[string]SpotCheck {
	out := make(map[string]SpotCheck, len(paths))
	for path, state := range platform.SpotCheckInUse(paths) {
		out[path] = SpotCheck(state)
	}
	return out
}
