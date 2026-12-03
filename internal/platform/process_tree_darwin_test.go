//go:build darwin

package platform

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestRunCommandTreeDarwinUsesPosixSpawnWithoutPinningFootprint(t *testing.T) {
	const spikeBytes = 128 << 20
	runtime.GC()
	debug.FreeOSMemory()
	before, ok := processPhysFootprint()
	if !ok {
		t.Fatal("failed to read Mach phys_footprint")
	}

	buf := make([]byte, spikeBytes)
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = byte(i/4096) | 1
	}
	peak, ok := processPhysFootprint()
	if !ok {
		t.Fatal("failed to read peak Mach phys_footprint")
	}
	if peak < before+(64<<20) {
		t.Fatalf("expected dirty spike in phys_footprint: before=%d peak=%d", before, peak)
	}

	// Run a subprocess while the 128 MiB heap spike is live and dirty.
	// Go's fork+execve converts dirty Go heap arenas to SM=COW in XNU,
	// preventing debug.FreeOSMemory (MADV_FREE_REUSABLE) from lowering
	// phys_footprint afterward; posix_spawn must leave them reclaimable.
	res, ran := RunCommandTree(exec.Command("/usr/bin/true"), 5*time.Second)
	if !ran || !res.OK {
		t.Fatalf("RunCommandTree(/usr/bin/true) failed: ran=%v res=%+v", ran, res)
	}
	runtime.KeepAlive(buf)
	buf = nil

	runtime.GC()
	debug.FreeOSMemory()
	after, ok := processPhysFootprint()
	if !ok {
		t.Fatal("failed to read post-free Mach phys_footprint")
	}
	reclaimed := uint64(0)
	if peak > after {
		reclaimed = peak - after
	}
	t.Logf("phys_footprint before=%d MiB peak=%d MiB after=%d MiB reclaimed=%d MiB",
		before>>20, peak>>20, after>>20, reclaimed>>20)
	if reclaimed < 64<<20 {
		t.Fatalf("phys_footprint stayed pinned after RunCommandTree + FreeOSMemory: before=%d peak=%d after=%d reclaimed=%d",
			before, peak, after, reclaimed)
	}
}

func TestRunCommandTreeDarwinContract(t *testing.T) {
	t.Run("stdin_stdout_stderr_and_exit_code", func(t *testing.T) {
		cmd := exec.Command("/bin/sh", "-c", "cat; echo err-line >&2; exit 7")
		cmd.Stdin = bytes.NewReader([]byte("hello-from-stdin\n"))
		res, ok := RunCommandTree(cmd, 5*time.Second)
		if !ok {
			t.Fatal("expected completed command")
		}
		if res.OK {
			t.Fatalf("expected non-OK result for exit 7: %+v", res)
		}
		if res.ExitCode == nil || *res.ExitCode != 7 {
			t.Fatalf("ExitCode = %v, want 7", res.ExitCode)
		}
		if string(res.Stdout) != "hello-from-stdin\n" {
			t.Fatalf("Stdout = %q, want %q", res.Stdout, "hello-from-stdin\n")
		}
		if strings.TrimSpace(string(res.Stderr)) != "err-line" {
			t.Fatalf("Stderr = %q, want %q", res.Stderr, "err-line")
		}
	})

	t.Run("dir_and_env", func(t *testing.T) {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", `printf "%s|%s" "$(pwd -P)" "$QC_SPAWN_TEST"`)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "QC_SPAWN_TEST=posix-spawn-ok")
		res, ok := RunCommandTree(cmd, 5*time.Second)
		if !ok || !res.OK {
			t.Fatalf("dir/env command failed: ok=%v res=%+v", ok, res)
		}
		want := dir + "|posix-spawn-ok"
		if string(res.Stdout) != want {
			t.Fatalf("Stdout = %q, want %q", res.Stdout, want)
		}
	})

	t.Run("timeout_kills_descendant_holding_pipe", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "should-not-exist")
		cmd := exec.Command("/bin/sh", "-c", "(sleep 5; touch \""+marker+"\") & exit 0")
		started := time.Now()
		_, ok := RunCommandTreeContext(context.Background(), cmd, 250*time.Millisecond)
		elapsed := time.Since(started)
		if ok {
			t.Fatal("expected timeout failure when descendant holds stdout open")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("timeout took %s; descendant likely escaped process group", elapsed)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("killed descendant wrote marker: %v", err)
		}
	})
}
