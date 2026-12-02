package platform

import "testing"

func TestMSIPresenceRequiresConfirmedUnknownProduct(t *testing.T) {
	if !MSIProductInstalled("invalid product code") {
		t.Fatal("invalid MSI query reported confirmed absence")
	}
	if MSIProductInstalled("{7451CDBF-EF2D-4537-B7A1-53D2D8B1E8FA}") {
		t.Fatal("unknown fixture product should be absent")
	}
}
