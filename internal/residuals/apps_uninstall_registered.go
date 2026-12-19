package residuals

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func appCommandStem(command string) string {
	exe, _ := SplitCommand(command)
	i := strings.LastIndexAny(exe, `/\`)
	file := exe[i+1:]
	if i := strings.LastIndexByte(file, '.'); i >= 0 {
		file = file[:i]
	}
	return asciiLower(file)
}

func appGenericHost(stem string) bool {
	switch stem {
	case "cmd", "powershell", "pwsh", "winget", "scoop", "choco", "chocolatey", "msiexec", "conhost", "explorer":
		return true
	}
	return false
}

func appCommandNeedsShell(command string) bool {
	if appGenericHost(appCommandStem(command)) {
		return true
	}
	exe, _ := SplitCommand(command)
	exe = asciiLower(exe)
	return strings.HasSuffix(exe, ".bat") || strings.HasSuffix(exe, ".cmd") || strings.HasSuffix(exe, ".ps1")
}

func appHiddenShell(command string) bool {
	switch appCommandStem(command) {
	case "msiexec", "winget", "scoop", "choco", "chocolatey":
		return true
	}
	return false
}

func prepareAppUninstallCommand(command string, app InstalledApp) string {
	out := strings.TrimSpace(command)
	has := func(flags ...string) bool {
		for _, token := range strings.Fields(asciiLower(command)) {
			for _, flag := range flags {
				if token == flag {
					return true
				}
			}
		}
		return false
	}
	switch appCommandStem(out) {
	case "winget":
		if !has("--scope") {
			switch app.RegistryRoot {
			case AppHKCU:
				out += " --scope user"
			case AppHKLM, AppHKLM32:
				out += " --scope machine"
			}
		}
		if !has("--disable-interactivity") {
			out += " --disable-interactivity"
		}
		if !has("--accept-source-agreements") {
			out += " --accept-source-agreements"
		}
		if !has("--silent", "-h") {
			out += " --silent"
		}
	case "choco", "chocolatey":
		if !has("-y", "--yes") {
			out += " -y"
		}
	}
	return out
}

// wingetForceCommand returns command with --force appended, or "" when the command
// is not winget's or already carries the flag. --force is winget's documented
// override for non-security blocks such as the portable hash check.
func wingetForceCommand(command string) string {
	if appCommandStem(command) != "winget" {
		return ""
	}
	for _, token := range strings.Fields(asciiLower(command)) {
		if token == "--force" {
			return ""
		}
	}
	return strings.TrimSpace(command) + " --force"
}

type registeredUninstallRuntime struct {
	shell         func(string, bool, bool) (uint32, error)
	executable    func(string, []string) (uint32, error)
	elevated      func() bool
	registered    func(InstalledApp) bool
	processes     func(string, string) bool
	directoryGone func(InstalledApp) bool
	remnants      func(InstalledApp) bool
	now           func() time.Time
	sleep         func(time.Duration)
}

func nativeRegisteredUninstallRuntime() registeredUninstallRuntime {
	return registeredUninstallRuntime{
		shell: platform.RunUninstallShell, executable: platform.RunUninstallExecutable,
		elevated: platform.IsElevated, processes: platform.HasRelatedAppProcess, remnants: registeredPayloadGone,
		registered: func(app InstalledApp) bool {
			return platform.AppRegistrationPresent(app.RegistryRoot.Label(), app.RegistrySubpath)
		},
		directoryGone: func(app InstalledApp) bool {
			if app.InstallLocation == nil || cleaner.IsSystemRootDir(*app.InstallLocation) || len(cleaner.Norm(*app.InstallLocation)) <= 3 {
				return false
			}
			_, err := os.Stat(*app.InstallLocation)
			return os.IsNotExist(err)
		}, now: time.Now, sleep: time.Sleep,
	}
}

// RunRegisteredAppUninstaller never deletes files itself. Vendor commands keep
// their original semantics; only observed installation state establishes success.
func RunRegisteredAppUninstaller(app InstalledApp) error {
	if runtime.GOOS != "windows" {
		return errors.New("Windows registered uninstall is unsupported on this platform")
	}
	return runRegisteredAppUninstaller(app, nativeRegisteredUninstallRuntime())
}

func runRegisteredAppUninstaller(app InstalledApp, r registeredUninstallRuntime) error {
	if app.Discovery != nil {
		return errors.New("discovered application requires its captured official operation")
	}
	if app.RegistryRoot != AppHKLM && app.RegistryRoot != AppHKLM32 && app.RegistryRoot != AppHKCU {
		return errors.New("application has no uninstall registration")
	}
	raw := app.QuietUninstallString
	if raw == nil {
		raw = app.UninstallString
	}
	if raw == nil {
		return errors.New("application has no uninstall command")
	}
	command := prepareAppUninstallCommand(*raw, app)
	stem := appCommandStem(*raw)
	unelevated := app.RegistryRoot == AppHKCU && (stem == "winget" || stem == "scoop" || stem == "choco" || stem == "chocolatey")
	var code uint32
	var err error
	forced := false
	if appCommandNeedsShell(command) {
		code, err = r.shell(command, appHiddenShell(command), unelevated)
		if err == nil && code == platform.WingetAdminContextProhibited && !unelevated && r.elevated() {
			code, err = r.shell(command, appHiddenShell(command), true)
		}
		// winget refuses a portable package whose files drifted from their recorded
		// hash. That is its own self-protection check, not a failed uninstall, and
		// --force is its documented override; retry here instead of asking the user
		// to run the same command by hand.
		if err == nil && code == platform.WingetHashMismatch {
			if forcedCommand := wingetForceCommand(command); forcedCommand != "" {
				forced = true
				code, err = r.shell(forcedCommand, appHiddenShell(forcedCommand), unelevated)
			}
		}
	} else {
		exe, args := SplitCommand(command)
		if exe == "" {
			return errors.New("invalid uninstall command")
		}
		code, err = r.executable(exe, args)
	}
	if err != nil {
		return err
	}
	installDir := ""
	if app.InstallLocation != nil && !cleaner.IsSystemRootDir(*app.InstallLocation) {
		if n := cleaner.Norm(*app.InstallLocation); len(n) > 3 {
			installDir = n
		}
	}
	if appGenericHost(stem) {
		stem = ""
	}
	if waitRegisteredUninstall(app, installDir, stem, code == 0, r) {
		return nil
	}
	if code == platform.WingetAdminContextProhibited {
		return errors.New("winget refused administrator context after desktop-user retry")
	}
	if code != 0 {
		return &UninstallerExitError{Code: code, Forced: forced}
	}
	if !r.registered(app) {
		return ErrUninstallNotSettled
	}
	return &StillRegisteredError{Name: app.Name}
}

// UninstallerExitError is the official uninstaller's own failure. The exit code is
// kept typed so the UI can explain it instead of printing raw English. Forced
// records that a winget --force retry was already attempted, so the notice can stop
// suggesting what the product just tried.
type UninstallerExitError struct {
	Code   uint32
	Forced bool
}

func (e *UninstallerExitError) Error() string {
	return fmt.Sprintf("uninstaller exited abnormally: exit code: %#x", e.Code)
}

// ErrUninstallNotSettled means the uninstaller exited but the installation has not
// settled yet; files may still be in use.
var ErrUninstallNotSettled = errors.New("uninstaller exited but installation did not settle; files may still be in use")

// StillRegisteredError means the uninstaller exited yet the entry is still listed.
type StillRegisteredError struct{ Name string }

func (e *StillRegisteredError) Error() string {
	return fmt.Sprintf("uninstaller exited but application remains registered: %s", e.Name)
}

const remnantSettle = 30 * time.Second

func waitRegisteredUninstall(app InstalledApp, installDir, stem string, childOK bool, r registeredUninstallRuntime) bool {
	deadline := r.now().Add(30 * time.Minute)
	var unregisteredAt, orphanedAt *time.Time
	stable, sawProcesses := 0, false
	var quietSince time.Time
	for r.now().Before(deadline) {
		registered := r.registered(app)
		processes := r.processes(installDir, stem)
		gone := r.directoryGone(app)
		now := r.now()
		if processes {
			sawProcesses = true
		}
		if registered {
			unregisteredAt = nil
		} else if unregisteredAt == nil {
			t := now
			unregisteredAt = &t
		}
		// Only a positively identified remnant can end the wait early.
		// A quiet UAC handoff alone still gets the full settlement window.
		// The process probe recognizes NSIS/Inno %TEMP% second stages, but a
		// renamed or custom one stays invisible, and NSIS removes its
		// uninstaller before the uninstall key, so the remnant must hold well
		// past ordinary teardown steps.
		if childOK && registered && !gone && !processes && r.remnants != nil {
			if quietSince.IsZero() {
				quietSince = now
			}
			if now.Sub(quietSince) >= remnantSettle {
				if r.remnants(app) {
					return false
				}
				quietSince = now
			}
		} else {
			quietSince = time.Time{}
		}
		settled := !processes && (gone || !registered && unregisteredAt != nil && now.Sub(*unregisteredAt) >= 3*time.Second)
		// A successful parent can disappear before UAC. Only processes seen in
		// this loop count; a vanished second stage gets 120s, not the failed
		// command's 15s window (P8).
		limit := time.Duration(0)
		if !processes && registered && !gone {
			if sawProcesses {
				limit = 120 * time.Second
			} else if !childOK {
				limit = 15 * time.Second
			}
		}
		if limit == 0 {
			orphanedAt = nil
		} else {
			if orphanedAt == nil {
				t := now
				orphanedAt = &t
			}
			if now.Sub(*orphanedAt) >= limit {
				return false
			}
		}
		if settled {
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

func RunRegisteredAppUninstallerReported(app InstalledApp) UninstallOutcome {
	return runRegisteredAppUninstallerReported(app, RunRegisteredAppUninstaller, func(app InstalledApp) bool {
		return platform.AppRegistrationPresent(app.RegistryRoot.Label(), app.RegistrySubpath)
	})
}

func runRegisteredAppUninstallerReported(app InstalledApp, run func(InstalledApp) error, registered func(InstalledApp) bool) UninstallOutcome {
	anchor := app.RegistrySubpath
	var identity *cleaner.TargetIdentity
	if app.InstallLocation != nil {
		anchor = *app.InstallLocation
		if id, ok := cleaner.CaptureIdentity(anchor); ok {
			identity = &id
		}
	}
	plan := core.NewCleanupPlan(core.EngineRuleRef(), []core.PlannedTarget{{Path: anchor, Operation: core.Operation{Kind: core.OpOfficialUninstall}, Identity: identity, Disposal: cleaner.Permanent}})
	// Plan steps serialize diagnostic strings. Preserve the typed vendor
	// error separately so the UI can classify it without parsing English.
	var cause error
	report := core.ExecuteRegisteredPlan(plan, 0, cleaner.NewCleanProgress(1, 0), func() error { cause = run(app); return cause }, func(core.CompletionCondition) rules.Evidence {
		if registered(app) {
			cause = &StillRegisteredError{Name: app.Name}
			return rules.Absent
		}
		return rules.Confirmed
	})
	if cause == nil {
		cause = core.ExecutionResult(report)
	}
	return UninstallOutcome{Result: cause, PlanExecutions: report.PlanExecutions}
}
