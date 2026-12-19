package platform

import (
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTreeBudgetDoesNotMaskErrorsOrLocks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a")
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, known, budget := probeTree(root, 2, time.Minute, 1, nil); known || !budget {
		t.Fatal(known, budget)
	}
	if _, known, budget := probeTree(path+".missing", 2, time.Minute, 1, nil); known || budget {
		t.Fatal(known, budget)
	}
	if _, known, budget := ProbeCleanupTree(root, true, func() bool { return true }); known || budget {
		t.Fatal(known, budget)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if locked, known, budget := probeTree(root, 2, time.Minute, 1, nil); !known || budget || len(locked) != 1 {
		t.Fatal(locked, known, budget)
	}
}

func TestUpdateCacheServiceActivity(t *testing.T) {
	for _, tc := range []struct {
		state      uint32
		idle, want bool
	}{
		{windows.SERVICE_STOPPED, false, true}, {windows.SERVICE_RUNNING, true, true}, {windows.SERVICE_RUNNING, false, false},
		{windows.SERVICE_START_PENDING, true, false}, {windows.SERVICE_STOP_PENDING, true, false}, {0, true, false},
	} {
		calls := 0
		got := updateCacheAvailable(tc.state, func() bool { calls++; return tc.idle })
		if got != tc.want || (calls == 1) != (tc.state == windows.SERVICE_RUNNING) {
			t.Fatal(tc, got, calls)
		}
	}
}
