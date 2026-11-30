//go:build !darwin

package platform

import "context"

func macDiskImageProbeFor(context.Context) macDiskImageProbe { return unknownMacDiskImage }
