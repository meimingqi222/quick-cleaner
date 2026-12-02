package core

import (
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"
)

var (
	memoryReleasePending atomic.Bool
	memoryReleaseLastNS  atomic.Int64
)

const (
	memoryReleaseDebounce    = 300 * time.Millisecond
	memoryReleaseMinInterval = 2 * time.Second
)

// ReleaseMemoryToOS coalesces requests after heavy scans, index encoding, or
// heap-to-mmap rebinds and returns idle Go heap pages to the OS so resident
// private memory drops promptly instead of waiting minutes for the scavenger.
func ReleaseMemoryToOS() {
	if testing.Testing() {
		return
	}
	if !memoryReleasePending.CompareAndSwap(false, true) {
		return
	}
	go func() {
		wait := memoryReleaseDebounce
		if last := memoryReleaseLastNS.Load(); last > 0 {
			if since := time.Since(time.Unix(0, last)); since < memoryReleaseMinInterval {
				if rem := memoryReleaseMinInterval - since; rem > wait {
					wait = rem
				}
			}
		}
		time.Sleep(wait)
		finishMemoryRelease(debug.FreeOSMemory)
	}()
}

func finishMemoryRelease(release func()) {
	defer memoryReleasePending.Store(false)
	release()
	memoryReleaseLastNS.Store(time.Now().UnixNano())
}
