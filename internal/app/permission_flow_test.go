package app

import (
	"context"
	"testing"
)

func TestPermissionGuideBlocksWorkUntilSettled(t *testing.T) {
	r, q := testRoot(t)
	r.permission.Open = true
	if r.start(false, nil, func(context.Context) func() { return nil }) {
		r.Cancel()
		dispatchNext(t, q)
		t.Fatal("work started while Full Disk Access onboarding was unresolved")
	}
	for _, scan := range []func(){r.Scan, r.scanJunk, r.scanApps, r.scanDisk, r.scanDev, r.scanDeclutter, r.scanOrphanResiduals, func() { r.scanSearch(false) }} {
		scan()
		if r.job != nil || r.junk.Scanning || r.apps.Scanning || r.disk.Scanning || r.dev.Scanning || r.declutter.Scanning || r.search.Indexing || r.apps.ResidualScanning {
			r.Cancel()
			t.Fatal("a scan entrypoint bypassed permission onboarding")
		}
	}
	r.dismissPermission()
	if !r.start(false, nil, func(context.Context) func() { return nil }) {
		t.Fatal("explicit Configure Later must retain manual limited-mode work")
	}
	dispatchNext(t, q)
}

func TestDismissedPermissionCheckCannotRestartDiskWork(t *testing.T) {
	r, q := testRoot(t)
	r.dashboard.MacOS = true
	r.permission.Open = true
	ready := make(chan struct{})
	r.hasFullDiskAccess = func() bool { <-ready; return true }
	watches, scans := 0, 0
	r.watchUninstalls = func() { watches++ }
	r.rescanAfterFDA = func() { scans++ }
	r.checkPermission()
	r.dismissPermission()
	close(ready)
	dispatchNext(t, q)
	if watches != 0 || scans != 0 || r.permission.Open || r.permission.Busy || r.dashboard.FullDiskAccess {
		t.Fatal("a stale permission check restarted work after Configure Later")
	}
}

func TestCancelDropsDeferredFDARescan(t *testing.T) {
	r, q := testRoot(t)
	r.dashboard.MacOS = true
	r.watchUninstalls = func() {}
	scans := 0
	r.rescanAfterFDA = func() { scans++ }
	r.start(false, nil, func(ctx context.Context) func() { <-ctx.Done(); return nil })
	r.grantFullDiskAccess()
	r.Cancel()
	dispatchNext(t, q)
	if scans != 0 || r.fdaRescanPending {
		t.Fatal("Cancel left an automatic rescan queued")
	}
}

func TestDiskWatcherRequiresConfirmedFullDiskAccess(t *testing.T) {
	for _, dismissed := range []bool{false, true} {
		r, _ := testRoot(t)
		r.dashboard.MacOS = true
		r.settings.MacOSFDADismissed = dismissed
		r.permission.Open = !dismissed
		starts := 0
		r.watchUninstalls = func() { starts++ }
		r.startDiskWatch()
		if starts != 0 {
			t.Fatal("startup watcher ran without Full Disk Access")
		}
		r.dismissPermission()
		r.startDiskWatch()
		if starts != 0 {
			t.Fatal("dismissing permission guidance authorized background scanning")
		}
		r.dashboard.FullDiskAccess = true
		r.startDiskWatch()
		r.startDiskWatch()
		if starts != 1 {
			t.Fatalf("confirmed access must start one watcher: %d", starts)
		}
	}
}

func TestFDAGrantQueuesOneRescanAfterCurrentWork(t *testing.T) {
	r, q := testRoot(t)
	r.dashboard.MacOS = true
	watches, scans := 0, 0
	r.watchUninstalls = func() { watches++ }
	r.rescanAfterFDA = func() { scans++ }
	if !r.start(false, nil, func(context.Context) func() { return nil }) {
		t.Fatal("could not start fixture work")
	}
	r.permission.Open = true
	r.grantFullDiskAccess()
	if scans != 0 || watches != 1 || !r.fdaRescanPending {
		t.Fatalf("grant lost its deferred work: scans=%d watches=%d pending=%v", scans, watches, r.fdaRescanPending)
	}
	dispatchNext(t, q)
	if scans != 1 || r.fdaRescanPending {
		t.Fatalf("authorized rescan did not resume once idle: scans=%d pending=%v", scans, r.fdaRescanPending)
	}
	r.grantFullDiskAccess()
	if scans != 1 || watches != 1 {
		t.Fatal("repeated access checks restarted scans or duplicated watchers")
	}
}

func TestPermissionPollingDoesNotInvalidateRunningWork(t *testing.T) {
	r, q := testRoot(t)
	finished := false
	r.start(false, nil, func(context.Context) func() { return func() { finished = true } })
	r.nextPermissionGeneration()
	dispatchNext(t, q)
	if !finished || r.job != nil {
		t.Fatal("FDA overlay generation discarded the active job's completion")
	}
}
