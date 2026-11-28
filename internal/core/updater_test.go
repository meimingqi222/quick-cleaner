package core_test

import (
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

func TestUpdaterSkipAndState(t *testing.T) {
	v := " v1.2 "
	if !core.IsSkipped("1.2", &v) || core.IsSkipped("1.2.0", &v) || core.IsSkipped("1.2", nil) {
		t.Fatal("skip normalization")
	}
	for k := core.UpdateIdle; k <= core.UpdateError; k++ {
		s := core.UpdateStatus{Kind: k, CurrentVersion: "1", LatestVersion: "2"}
		if got := s.WantsAttention(); got != (k >= core.UpdateAvailable) {
			t.Fatalf("attention %v", k)
		}
		if got := s.LatestVersionValue(); (got != nil) != (k >= core.UpdateAvailable && k <= core.UpdateInstalling) {
			t.Fatalf("latest %v", k)
		}
	}
	if core.FirstCheckDelayMS != 10000 || core.CheckIntervalMS != 14400000 {
		t.Fatal("cadence")
	}
}
