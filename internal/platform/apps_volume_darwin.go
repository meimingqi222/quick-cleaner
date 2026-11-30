package platform

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// Snapshot mounted disk images once per inventory round. An external disk or
// another APFS volume can hold a real installation; its device number is not
// evidence of an installer image.
func macDiskImageProbeFor(ctx context.Context) macDiskImageProbe {
	out, ok := macInventoryCommand(ctx, time.Second, "/usr/bin/hdiutil", "info", "-plist")
	if !ok || !out.OK || len(bytes.TrimSpace(out.Stderr)) != 0 || len(out.Stdout) > 8<<20 {
		return unknownMacDiskImage
	}
	cmd := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", "-")
	cmd.Stdin = bytes.NewReader(out.Stdout)
	converted, ok := RunCommandTreeContext(ctx, cmd, time.Second)
	if !ok || !converted.OK || len(bytes.TrimSpace(converted.Stderr)) != 0 {
		return unknownMacDiskImage
	}
	return macDiskImageProbeFromJSON(converted.Stdout)
}
