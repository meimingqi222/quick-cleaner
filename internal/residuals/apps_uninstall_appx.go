package residuals

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

// AppxUninstallError records a failed Windows Store / MSIX package removal from
// PackageManager. The HRESULT code and platform detail stay typed so the UI can
// explain what happened without deleting files as a fallback.
type AppxUninstallError struct {
	Code   uint32
	Detail string
}

func (e *AppxUninstallError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("Store app removal failed (%#x): %s", e.Code, e.Detail)
	}
	return fmt.Sprintf("Store app removal failed: %#x", e.Code)
}

type storeUninstallRuntime struct {
	remove    func(string) (uint32, string, error)
	present   func(string) bool
	processes func(string, string) bool
	now       func() time.Time
	sleep     func(time.Duration)
}

func nativeStoreUninstallRuntime() storeUninstallRuntime {
	return storeUninstallRuntime{
		remove:    platform.UninstallWindowsStoreApp,
		present:   platform.WindowsStoreAppPresent,
		processes: platform.HasRelatedAppProcess,
		now:       time.Now,
		sleep:     time.Sleep,
	}
}

// RunStoreAppUninstaller delegates removal to Windows PackageManager and proves
// completion solely from observed package absence and process exit.
func RunStoreAppUninstaller(app InstalledApp) error {
	if runtime.GOOS != "windows" {
		return errors.New("Windows Store uninstall is unsupported on this platform")
	}
	return runStoreAppUninstaller(app, nativeStoreUninstallRuntime())
}

func runStoreAppUninstaller(app InstalledApp, r storeUninstallRuntime) error {
	if app.IsSystemComponent {
		return errors.New("system component cannot be uninstalled")
	}
	if !app.IsAppxPackage() || !platform.ValidAppxPackageFullName(app.RegistrySubpath) {
		return errors.New("application is not a valid Windows Store package")
	}
	code, detail, err := r.remove(app.RegistrySubpath)
	if err != nil {
		return err
	}
	installDir := ""
	if app.InstallLocation != nil && !cleaner.IsSystemRootDir(*app.InstallLocation) {
		if n := cleaner.Norm(*app.InstallLocation); len(n) > 3 {
			installDir = n
		}
	}
	if waitStoreAppUninstall(app.RegistrySubpath, installDir, code == 0, r) {
		return nil
	}
	if code != 0 {
		return &AppxUninstallError{Code: code, Detail: strings.TrimSpace(detail)}
	}
	if !r.present(app.RegistrySubpath) {
		return ErrUninstallNotSettled
	}
	return &StillRegisteredError{Name: app.Name}
}

func waitStoreAppUninstall(packageFullName, installDir string, commandOK bool, r storeUninstallRuntime) bool {
	deadline := r.now().Add(5 * time.Minute)
	var absentAt, stuckAt *time.Time
	stable := 0
	for r.now().Before(deadline) {
		present := r.present(packageFullName)
		running := installDir != "" && r.processes(installDir, "")
		now := r.now()
		if present {
			absentAt = nil
			if stuckAt == nil {
				t := now
				stuckAt = &t
			}
			limit := 15 * time.Second
			if !commandOK {
				limit = 3 * time.Second
			}
			if now.Sub(*stuckAt) >= limit {
				return false
			}
		} else {
			stuckAt = nil
			if absentAt == nil {
				t := now
				absentAt = &t
			}
		}
		if !present && !running && absentAt != nil && now.Sub(*absentAt) >= 1500*time.Millisecond {
			stable++
		} else {
			stable = 0
		}
		if stable >= 4 {
			return true
		}
		r.sleep(500 * time.Millisecond)
	}
	return false
}

func RunStoreAppUninstallerReported(app InstalledApp) UninstallOutcome {
	return runStoreAppUninstallerReported(app, RunStoreAppUninstaller, platform.WindowsStoreAppPresent)
}

func runStoreAppUninstallerReported(app InstalledApp, run func(InstalledApp) error, present func(string) bool) UninstallOutcome {
	anchor := app.RegistrySubpath
	var identity *cleaner.TargetIdentity
	if app.InstallLocation != nil {
		anchor = *app.InstallLocation
		if id, ok := cleaner.CaptureIdentity(anchor); ok {
			identity = &id
		}
	}
	plan := core.NewCleanupPlan(core.EngineRuleRef(), []core.PlannedTarget{{Path: anchor, Operation: core.Operation{Kind: core.OpOfficialUninstall}, Identity: identity, Disposal: cleaner.Permanent}})
	report := core.ExecuteRegisteredPlan(plan, 0, cleaner.NewCleanProgress(1, 0), func() error { return run(app) }, func(core.CompletionCondition) rules.Evidence {
		if present(app.RegistrySubpath) {
			return rules.Absent
		}
		return rules.Confirmed
	})
	return UninstallOutcome{Result: core.ExecutionResult(report), PlanExecutions: report.PlanExecutions}
}
