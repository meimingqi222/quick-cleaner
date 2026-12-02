package core

import "testing"

func TestMemoryReleaseKeepsPendingUntilFinished(t *testing.T) {
	memoryReleasePending.Store(true)
	t.Cleanup(func() { memoryReleasePending.Store(false); memoryReleaseLastNS.Store(0) })
	finishMemoryRelease(func() {
		if !memoryReleasePending.Load() {
			t.Error("concurrent release can start while reclamation is running")
		}
	})
	if memoryReleasePending.Load() || memoryReleaseLastNS.Load() == 0 {
		t.Fatal("release did not publish completion")
	}
}
