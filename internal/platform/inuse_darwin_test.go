package platform

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSpotCheckUsesGlobalInventoryForLargeCaches(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "go-build")
	if err := os.MkdirAll(filepath.Join(cache, "00"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "00", "cached-a"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	free, unknown := cache+"-free", cache+"-unknown"
	original := detectInUseForSpotCheck
	defer func() { detectInUseForSpotCheck = original }()
	var requested []string
	detectInUseForSpotCheck = func(ctx context.Context, paths []string) map[string]InUseBusyInfo {
		if ctx.Err() != nil {
			t.Fatal("spot check started with a cancelled context")
		}
		requested = append([]string(nil), paths...)
		return map[string]InUseBusyInfo{cache: {Open: true}, unknown: {Unknown: true}}
	}
	paths := []string{cache, free, unknown}
	got := SpotCheckInUse(paths)
	if !reflect.DeepEqual(requested, paths) {
		t.Fatalf("cache spot check did not use the batch inventory: requested=%q", requested)
	}
	if got[cache] != InUseBusy || got[free] != InUseClear || got[unknown] != InUseUnknown {
		t.Fatalf("occupancy states changed: got=%+v", got)
	}
}

func TestInUseSpotCheckDirectoryTimeout(t *testing.T) {
	args, timeout := inUseSpotCheckOptions("/cache", true)
	if !reflect.DeepEqual(args, []string{"-F0n", "+D", "/cache"}) || timeout != 30*time.Second {
		t.Fatalf("directory options: %v, %v", args, timeout)
	}
	args, timeout = inUseSpotCheckOptions("/file", false)
	if !reflect.DeepEqual(args, []string{"-F0n", "/file"}) || timeout != 3*time.Second {
		t.Fatalf("file options: %v, %v", args, timeout)
	}
}

func TestInUseCancelledScanReportsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := t.TempDir()
	if got := DetectInUseContext(ctx, []string{path})[path]; !got.Unknown {
		t.Fatalf("cancelled occupancy probe must not report clear: %+v", got)
	}
}

func TestInUseLsofParsing(t *testing.T) {
	raw := []byte("p100\x00n/self\x00\np200\x00n/child\x00\np300\x00n/cache/open\x00nsocket\x00\n")
	if !inUseComplete(raw) || inUseComplete([]byte("p300\x00n/truncated")) {
		t.Fatal("completeness")
	}
	got := inUsePaths(raw, map[int]bool{100: true, 200: true})
	if !reflect.DeepEqual(got, []string{"/cache/open"}) {
		t.Fatalf("paths %q", got)
	}
	self := os.Getpid()
	excluded := inUseExcluded([]inUseProcess{{pid: self + 1, parent: self}, {pid: self + 2, parent: self + 1}})
	if !excluded[self+2] {
		t.Fatal("descendant exclusion")
	}
}
func TestInUseAppCandidates(t *testing.T) {
	procs := []inUseProcess{{command: "/applications/notion.app/contents/macos/notion"}, {command: "/applications/helper.app/x"}}
	if inUseOwningApp("/cache/notion.id.ShipIt", procs) != "notion" {
		t.Fatal("shell stripping")
	}
	if inUseOwningApp("/cache/helper", procs) != "" {
		t.Fatal("generic candidate")
	}
}
