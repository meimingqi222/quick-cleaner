//go:build darwin

package platform

import (
	"fmt"
	"reflect"
	"testing"
)

func TestFSEventForwarderCoalescesAndSignalsRescanOnOverflow(t *testing.T) {
	roots := []string{"/Users/test/.Trash", "/Applications", "/Applications/Utilities"}

	// Case 1: burst larger than per-callback batch limit collapses to watched roots.
	out := make(chan []string, 2)
	f := &fseventForwarder{out: out, roots: roots}
	for i := 0; i < fseventForwardBatchLimit+50; i++ {
		f.add(fmt.Sprintf("/Users/test/.Trash/Big.app/Contents/Resources/file-%d", i), 0, uint64(i))
	}
	f.add("/Users/test/.Trash/Big.app", 0, 999)
	f.flush()

	if len(out) != 1 {
		t.Fatalf("expected 1 coalesced batch, got %d", len(out))
	}
	if got := <-out; !reflect.DeepEqual(got, roots) {
		t.Fatalf("overflow batch=%q want roots=%q", got, roots)
	}

	// Case 2: full channel holding nested-only paths gets evicted for a root rescan signal.
	small := make(chan []string, 1)
	f2 := &fseventForwarder{out: small, roots: roots}
	f2.add("/Users/test/.Trash/Big.app/Contents/nested", 0, 1)
	f2.flush()
	f2.add("/Applications/Other.app", 0, 2)
	f2.flush()

	if got := <-small; !reflect.DeepEqual(got, roots) {
		t.Fatalf("channel-full fallback=%q want roots=%q", got, roots)
	}
}
