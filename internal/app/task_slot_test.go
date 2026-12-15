package app

import (
	"context"
	"strings"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

func TestTaskSlotBeginCancelContextAndRun(t *testing.T) {
	var slot taskSlot

	ctx1, gen1 := slot.Begin(context.Background())
	if gen1 != 1 || !slot.IsCurrent(gen1) || ctx1.Err() != nil {
		t.Fatalf("unexpected initial slot state: gen=%d current=%v err=%v", gen1, slot.IsCurrent(gen1), ctx1.Err())
	}

	ctx2, gen2 := slot.Begin(context.Background())
	if gen2 != 2 || ctx1.Err() == nil || slot.IsCurrent(gen1) || !slot.IsCurrent(gen2) || ctx2.Err() != nil {
		t.Fatalf("Begin did not cancel/supersede gen1: ctx1=%v ctx2=%v gen2=%d", ctx1.Err(), ctx2.Err(), gen2)
	}

	canceledGen := slot.Cancel()
	if canceledGen != 3 || ctx2.Err() == nil || slot.IsCurrent(gen2) || slot.Current() != canceledGen {
		t.Fatalf("Cancel did not invalidate slot: canceledGen=%d current=%d ctx2=%v", canceledGen, slot.Current(), ctx2.Err())
	}

	// Context shares the same active context across concurrent batches until Cancel/Begin.
	batchA, batchGenA := slot.Context(context.Background())
	batchB, batchGenB := slot.Context(context.Background())
	if batchA != batchB || batchGenA != batchGenB {
		t.Fatal("Context did not share active context across sibling batches")
	}
	slot.Cancel()
	if batchA.Err() == nil {
		t.Fatal("Cancel did not abort shared Context")
	}

	// Run recovers panics and invokes onPanic on main thread; superseded Run drops both.
	r, q := testRoot(t)
	var runSlot taskSlot
	gotPanic := ""
	runSlot.Run(r, "test-slot", func(context.Context) func() {
		panic("boom")
	}, func(rec any) {
		gotPanic = rec.(string)
	})
	dispatchNext(t, q)
	if gotPanic != "boom" {
		t.Fatalf("onPanic got %q, want boom", gotPanic)
	}

	staleCalled := false
	runSlot.Run(r, "test-slot", func(context.Context) func() {
		return func() { staleCalled = true }
	}, nil)
	runSlot.Cancel()
	dispatchNext(t, q)
	if staleCalled {
		t.Fatal("superseded Run commit executed after Cancel")
	}
}

func TestConfirmDialogDoesNotCollideWithWorkerGeneration(t *testing.T) {
	r, _ := testRoot(t)
	r.generation = 7
	r.junk.Scanned = true
	r.junk.Categories = []core.CategorySummary{{
		Category: core.UserCache,
		Items:    []core.ScanItem{{Path: "/tmp/app-cache", Recommended: true}},
	}}
	r.junkBusy = map[string]core.Busy{"/tmp/app-cache": {Open: true}}
	r.junkBusyGen = 7
	r.junkBusySet = true

	r.ask("Confirm", "Detail", func() {})
	if r.generation != 7 {
		t.Fatalf("ask mutated worker generation: got %d want 7", r.generation)
	}
	if !r.confirming || r.confirmation.ID == "" {
		t.Fatalf("expected confirmation dialog open, got %+v", r.confirmation)
	}
	r.applyReadyJunkBusy()
	if b := r.junk.Categories[0].Items[0].Busy; b == nil || !b.Open {
		t.Fatalf("opening confirmation dialog invalidated ready junk busy badges: %+v", b)
	}
}

func TestCopyProcessCommandResetsViaCopiedSlotAcrossScanGenerations(t *testing.T) {
	r, q := testRoot(t)
	r.copiedSlot.Cancel() // ensure clean baseline
	r.status.CommandCopied = true
	_, gen := r.copiedSlot.Begin(r.ctx)
	r.generation++ // simulate unrelated scan/dialog advancing worker generation
	go func() {
		r.publish(func() {
			if r.copiedSlot.IsCurrent(gen) {
				r.status.CommandCopied = false
			}
		})
	}()
	dispatchNext(t, q)
	if r.status.CommandCopied {
		t.Fatal("CommandCopied stuck after worker generation changed")
	}
}

func TestJunkPrepareRecoversPanicAndHonorsCancel(t *testing.T) {
	r, q := testRoot(t)
	r.junk.Scanned = true
	r.junk.Categories = []core.CategorySummary{{
		Category: core.UserCache,
		Items:    []core.ScanItem{{Path: "/tmp/cleanable", Recommended: true}},
	}}
	r.junk.Selected = map[string]bool{"/tmp/cleanable": true}

	// 1. Panic in findRunningApps clears Preparing and surfaces failure instead of wedging UI.
	r.findRunningApps = func([]core.ScanItem) []core.RunningApp {
		panic("probe crash")
	}
	r.requestJunkClean()
	if !r.junk.Preparing {
		t.Fatal("expected Preparing=true while findRunningApps runs")
	}
	dispatchNext(t, q)
	if r.junk.Preparing {
		t.Fatal("Preparing remained true after findRunningApps panic")
	}
	if !strings.Contains(r.dashboard.StatusText, "probe crash") {
		t.Fatalf("expected panic reported to status text, got %q", r.dashboard.StatusText)
	}

	// 2. Cancel during findRunningApps clears Preparing immediately and drops late callback.
	gate := make(chan struct{})
	proceed := make(chan struct{})
	returned := false
	r.closeApps = func([]core.RunningApp, func() bool) []core.Text {
		returned = true
		return nil
	}
	r.findRunningApps = func([]core.ScanItem) []core.RunningApp {
		close(gate)
		<-proceed
		return nil
	}
	r.requestJunkClean()
	<-gate
	r.Cancel()
	if r.junk.Preparing {
		t.Fatal("Cancel did not clear junk.Preparing")
	}
	close(proceed)
	dispatchNext(t, q)
	if returned || r.confirming || r.job != nil {
		t.Fatalf("stale prepare callback ran after Cancel (returned=%v confirming=%v job=%v)", returned, r.confirming, r.job)
	}
}

func TestJunkPrepareDropsSupersededSelection(t *testing.T) {
	for _, action := range []string{"dialog", "exclude", "deselect"} {
		t.Run(action, func(t *testing.T) {
			r, q, chrome, _ := ownerCleanRoot(t)
			r.requestJunkClean()
			switch action {
			case "dialog":
				r.ask("Other task", "Details", func() {})
				if !r.confirming {
					t.Fatal("intervening confirmation did not open")
				}
				r.resolveConfirmation(r.confirmation.ID, false)
			case "exclude":
				r.junkActions().Exclude(chrome)
				t.Cleanup(func() { r.junkActions().RemoveExclusion(chrome) })
			case "deselect":
				r.junkActions().ToggleItem(chrome)
			}
			dispatchNext(t, q)
			if r.junk.Preparing || r.confirming || r.job != nil {
				t.Fatalf("superseded owner check survived %s: preparing=%v confirming=%v job=%v", action, r.junk.Preparing, r.confirming, r.job)
			}
		})
	}
}
