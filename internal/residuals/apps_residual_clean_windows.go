package residuals

import (
	"context"
	"errors"
	"log"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// CleanAppResiduals consumes explicitly selected, post-uninstall residuals. The
// caller must establish application absence before invoking this destructive API.
func CleanAppResiduals(ctx context.Context, items []ResidualItem, progress *cleaner.CleanProgress) core.CleanReport {
	r := platform.WindowsResidualCleanAdapter{Context: ctx}
	var owner *InstalledApp
	for _, item := range items {
		if item.registeredOwner != nil {
			owner = item.registeredOwner
			break
		}
	}
	if owner != nil && !RegisteredRemnantsAllowed(ctx, *owner, items) {
		var report core.CleanReport
		for _, item := range items {
			report.RecordTarget(windowsResidualFailure(item.Kind), cleaner.CleanSkipped)
		}
		return report
	}
	return cleanWindowsResidualsWith(ctx, items, progress, windowsResidualCleaner{
		pending: r.PendingRenameWords,
		terminate: func(paths []string, allowed func(string) bool) {
			if owner == nil {
				_ = r.TerminateUnder(paths, allowed)
			}
		},
		stopService: func(name string) { _ = r.StopService(name) },
		absent: func(kind ResidualKind) (bool, bool) {
			if kind.Type == ResidualScheduledTask {
				return r.TaskAbsent(kind.Path)
			}
			return r.RegistryAbsent(kind.Root.Label(), kind.Path, kind.Name, kind.Type == ResidualRegistryValue)
		},
		remove: func(kind ResidualKind) error {
			// Keep the registration as a retry entry until the reviewed folder
			// has gone. A failed recycle must never strand a locked shell extension.
			if owner != nil {
				dir := liveRemnantDirectory(ctx, *owner)
				if !remnantRegistrationReady(dir) {
					return errors.New("registration changed or installation folder remains")
				}
			}
			if kind.Type == ResidualScheduledTask {
				return r.DeleteTask(kind.Path)
			}
			if kind.Type == ResidualRegistryValue && kind.Root == AppHKCU && platform.IsWindowsUserEnvironmentKey(kind.Path) {
				return r.DeleteUserEnvironmentValue(kind.Name, kind.windowsEnvValueHash)
			}
			return r.DeleteRegistry(kind.Root.Label(), kind.Path, kind.Name, kind.Type == ResidualRegistryValue)
		},
		dispose: func(path string, disposal cleaner.Disposal, p *cleaner.CleanProgress) cleaner.CleanResult {
			switch disposal {
			case cleaner.RecycleBin:
				if owner != nil {
					if !RegisteredRemnantsAllowed(ctx, *owner, items) {
						return p.Fail(path, cleaner.FailChanged)
					}
					// The reviewed folder holds only DLLs. One Explorer keeps
					// mapped would refuse the whole recycle until a reboot.
					if n, err := platform.QuarantineMappedImages(path); err != nil {
						log.Printf("残留目录占用的 DLL 未能移出：%s: %v", path, err)
					} else if n > 0 {
						log.Printf("残留目录中 %d 个被占用的 DLL 已移出，重启后删除：%s", n, path)
					}
				}
				return cleaner.RecyclePathWith(path, p, r.MoveToTrash)
			case cleaner.Permanent:
				return cleaner.CleanPath(path, p)
			default:
				return p.Fail(path, cleaner.FailOther)
			}
		},
		wait: windowsResidualWait,
	})
}

// Windows keeps occupancy evidence empty, matching the original Windows API.
// Cleanup relies on native sharing errors rather than a fabricated vacancy scan.
func DetectAppResidualOccupancy(_ context.Context, _ InstalledApp) ResidualOccupancy {
	return ResidualOccupancy{}
}
