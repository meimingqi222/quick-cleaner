package residuals

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

const (
	msiExitRebootRequired   = 3010
	msiExitAlreadyUninstall = 1605
	msiExitAnotherInstall   = 1618
	msiExitUserCancelled    = 1602
)

type suiteUninstallRuntime struct {
	executable func(string, []string) (uint32, error)
	product    func(string) (platform.MSIProduct, bool)
	msiexec    func() string
	now        func() time.Time
	sleep      func(time.Duration)
}

func nativeSuiteUninstallRuntime() suiteUninstallRuntime {
	return suiteUninstallRuntime{
		executable: platform.RunUninstallExecutable,
		product:    platform.ReadMSIProduct,
		msiexec:    platform.MsiExecPath,
		now:        time.Now,
		sleep:      time.Sleep,
	}
}

// RunSuiteRecoveryUninstaller performs the conservative MSI recovery path:
// exact product codes only, refreshed cache validation before every step, and
// post-step verification through Windows Installer state. It never falls back
// to deleting files when a step fails.
func RunSuiteRecoveryUninstaller(app InstalledApp) error {
	if runtime.GOOS != "windows" {
		return errors.New("Windows suite recovery uninstall is unsupported on this platform")
	}
	return runSuiteRecoveryUninstaller(app, nativeSuiteUninstallRuntime())
}

func runSuiteRecoveryUninstaller(app InstalledApp, r suiteUninstallRuntime) error {
	if app.Suite == nil || !app.Suite.CanRecover() {
		return errors.New("suite recovery uninstall is unavailable")
	}
	msiexec := r.msiexec()
	if msiexec == "" {
		return errors.New("Windows Installer executable is unavailable")
	}
	steps := app.Suite.RecoveryProducts()
	if len(steps) == 0 {
		return errors.New("suite has no recoverable MSI products")
	}
	dead := map[string]bool{}
	if dir, available := core.ConfigDir(); available {
		for _, entry := range readDeadMSIEvidence(dir) {
			if entry.SuiteID == app.Suite.ID {
				dead[strings.ToUpper(entry.ProductCode)] = true
			}
		}
	}
	var firstSatelliteFailure error
	for _, step := range steps {
		code := step.Product.ProductCode
		satellite := step.Role == SuiteProductSatellite
		if satellite && dead[strings.ToUpper(code)] {
			// Proven dead once already: the official path cannot resurrect it,
			// and retrying would waste minutes failing again. The strip path is
			// the way out; recovery simply no longer attempts it.
			continue
		}
		fact, installed := r.product(code)
		if !installed {
			continue
		}
		fail := func(err error) error {
			if satellite {
				// Satellites are independent products with no interdependency:
				// a dead one must not block the healthy ones behind it. The
				// death is typed evidence — exactly what later opens the strip
				// path — and the sequence continues.
				RecordDeadMSIProduct(app.Suite.ID, err)
				if firstSatelliteFailure == nil {
					firstSatelliteFailure = err
				}
				return nil
			}
			return err
		}
		if !fact.CachedPackagePresent || !fact.CachedPackageValid {
			if err := fail(&SuiteCacheInvalidError{ProductName: step.Product.ProductName, ProductCode: code}); err != nil {
				return err
			}
			continue
		}
		// Burn-chained MSIs (the exact damage class this recovery targets) abort
		// their uninstall sequence inside WixDependencyCheck when run outside the
		// bundle, yet still exit 0 and log a fake removal success. Real-machine
		// evidence 2026-11-30: VS2012 Devenv 资源 "uninstalled" twice with status
		// 0 while registration stayed fully intact; IGNOREDEPENDENCIES=ALL made
		// the same product actually unregister. Verification below is what caught
		// the no-op — never trust the exit code alone.
		exit, err := r.executable(msiexec, []string{"/x", code, "IGNOREDEPENDENCIES=ALL", "/passive", "/norestart"})
		if err != nil {
			return err
		}
		if exit == msiExitRebootRequired {
			return &SuiteRebootRequiredError{ProductName: step.Product.ProductName, ProductCode: code}
		}
		if exit != 0 && exit != msiExitAlreadyUninstall {
			stepErr := &SuiteStepError{ProductName: step.Product.ProductName, ProductCode: code, ExitCode: exit}
			if msiRetryableExit(exit) {
				return stepErr
			}
			if err := fail(stepErr); err != nil {
				return err
			}
			continue
		}
		if !waitMSIProductGone(code, r, 2*time.Minute) {
			if err := fail(&SuiteStepIncompleteError{ProductName: step.Product.ProductName, ProductCode: code}); err != nil {
				return err
			}
		}
	}
	return firstSatelliteFailure
}

func msiRetryableExit(exit uint32) bool {
	return exit == msiExitAnotherInstall || exit == msiExitUserCancelled
}

func waitMSIProductGone(productCode string, r suiteUninstallRuntime, budget time.Duration) bool {
	deadline := r.now().Add(budget)
	stable := 0
	for r.now().Before(deadline) {
		_, installed := r.product(productCode)
		if !installed {
			stable++
			if stable >= 2 {
				return true
			}
		} else {
			stable = 0
		}
		r.sleep(500 * time.Millisecond)
	}
	return false
}

type SuiteStepError struct {
	ProductName, ProductCode string
	ExitCode                 uint32
}

func (e *SuiteStepError) Error() string {
	return fmt.Sprintf("suite MSI recovery failed for %s (%s): exit code %#x", e.ProductName, e.ProductCode, e.ExitCode)
}

type SuiteStepIncompleteError struct{ ProductName, ProductCode string }

func (e *SuiteStepIncompleteError) Error() string {
	return fmt.Sprintf("suite MSI recovery did not remove %s (%s)", e.ProductName, e.ProductCode)
}

type SuiteCacheInvalidError struct{ ProductName, ProductCode string }

func (e *SuiteCacheInvalidError) Error() string {
	return fmt.Sprintf("cached MSI for %s (%s) is missing or no longer matches", e.ProductName, e.ProductCode)
}

type SuiteRebootRequiredError struct{ ProductName, ProductCode string }

func (e *SuiteRebootRequiredError) Error() string {
	return fmt.Sprintf("suite MSI recovery requires reboot after %s (%s)", e.ProductName, e.ProductCode)
}
