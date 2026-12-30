package platform

import (
	"context"
	"os"
	"runtime"
	"sync"
)

type InUseState uint8

const (
	InUseClear InUseState = iota
	InUseBusy
	InUseUnknown
)

type InUseBusyInfo struct {
	App           string
	Open, Unknown bool
}

var detectInUseForSpotCheck func(context.Context, []string) map[string]InUseBusyInfo

func DetectInUse(paths []string) map[string]InUseBusyInfo {
	return DetectInUseContext(context.Background(), paths)
}

func SpotCheckInUse(paths []string) map[string]InUseState {
	out := make(map[string]InUseState, len(paths))
	if runtime.GOOS == "darwin" {
		// Recursive lsof +D times out on large caches before any file can be
		// deleted. The global inventory sees open handles without walking them.
		detect := detectInUseForSpotCheck
		if detect == nil {
			detect = DetectInUseContext
		}
		detected := detect(context.Background(), paths)
		for _, path := range paths {
			state := InUseClear
			switch info := detected[path]; {
			case info.Unknown:
				state = InUseUnknown
			case info.Open:
				state = InUseBusy
			}
			out[path] = state
		}
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	jobs := make(chan string)
	// Directory queries are independent: a slow recursive lsof must not turn
	// unrelated files into Unknown or serialize every directory deadline.
	for range min(8, len(paths)) {
		wg.Go(func() {
			for path := range jobs {
				state := InUseUnknown
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					state = InUseClear
				} else {
					open, known := IsOpen(path)
					switch {
					case !known:
						state = InUseUnknown
					case open:
						state = InUseBusy
					default:
						state = InUseClear
					}
				}
				mu.Lock()
				out[path] = state
				mu.Unlock()
			}
		})
	}
	for _, path := range paths {
		jobs <- path
	}
	close(jobs)
	wg.Wait()
	return out
}
