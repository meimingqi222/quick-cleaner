//go:build !windows

package cleaner

import (
	"testing"
	"time"
)

func setCreationTime(*testing.T, string, time.Time) {}
