package app

import (
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func TestStatusDiskOverviewPrefersSystemVolumeOverLargerExternal(t *testing.T) {
	r, q := testRoot(t)
	external := diskindex.VolumeFromMountPointWithLabel("/Volumes/External", "External")
	internal := diskindex.VolumeFromMountPointWithLabel("/", "Macintosh HD")
	r.systemMount = func() string { return "/" }
	r.listVolumes = func() []diskindex.VolumeID { return []diskindex.VolumeID{external, internal} }
	r.volumeSpace = func(v diskindex.VolumeID) (uint64, uint64, bool) {
		switch v {
		case external:
			return 2_000_000_000_000, 10_000_000_000, true
		case internal:
			return 500_000_000_000, 180_000_000_000, true
		default:
			return 0, 0, false
		}
	}

	r.loadVolumes()
	dispatchNext(t, q)

	if r.disk.Volume != internal {
		t.Fatalf("default disk volume = %#v, want internal %#v", r.disk.Volume, internal)
	}
	if r.status.DiskTotal != 500_000_000_000 || r.status.DiskFree != 180_000_000_000 {
		t.Fatalf("status disk = (%d total, %d free), want internal (500GB, 180GB)", r.status.DiskTotal, r.status.DiskFree)
	}
	if r.dashboard.DiskSize != core.FmtSize(500_000_000_000) {
		t.Fatalf("dashboard disk size = %q, want %q", r.dashboard.DiskSize, core.FmtSize(500_000_000_000))
	}

	// Updating an external volume's space must not overwrite the main-disk health overview.
	r.setVolumeSpace(external, 2_000_000_000_000, 20_000_000_000)
	if r.status.DiskTotal != 500_000_000_000 || r.status.DiskFree != 180_000_000_000 {
		t.Fatalf("external space refresh overwrote status disk: (%d, %d)", r.status.DiskTotal, r.status.DiskFree)
	}

	// Updating the primary volume's space refreshes the health overview too.
	r.setVolumeSpace(internal, 500_000_000_000, 195_000_000_000)
	if r.status.DiskTotal != 500_000_000_000 || r.status.DiskFree != 195_000_000_000 {
		t.Fatalf("internal space refresh did not update status disk: (%d, %d)", r.status.DiskTotal, r.status.DiskFree)
	}
}

func TestStatusDiskOverviewMatchesNonFirstSystemDrive(t *testing.T) {
	r, q := testRoot(t)
	driveC := diskindex.VolumeFromDriveLetter('C')
	driveD := diskindex.VolumeFromDriveLetter('D')
	r.systemMount = func() string { return `D:\` }
	r.listVolumes = func() []diskindex.VolumeID { return []diskindex.VolumeID{driveC, driveD} }
	r.volumeSpace = func(v diskindex.VolumeID) (uint64, uint64, bool) {
		switch v {
		case driveC:
			return 2_000_000_000_000, 50_000_000_000, true
		case driveD:
			return 1_000_000_000_000, 400_000_000_000, true
		default:
			return 0, 0, false
		}
	}

	r.loadVolumes()
	dispatchNext(t, q)

	if r.disk.Volume != driveD || r.status.DiskTotal != 1_000_000_000_000 || r.status.DiskFree != 400_000_000_000 {
		t.Fatalf("primary selection = (%#v, %d, %d), want D: (1TB, 400GB)", r.disk.Volume, r.status.DiskTotal, r.status.DiskFree)
	}
}
