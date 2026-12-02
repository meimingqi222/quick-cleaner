package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type residualEnvironmentFixture struct {
	current string
	readErr error
	deleted bool
}

func (f *residualEnvironmentFixture) GetStringValue(string) (string, uint32, error) {
	return f.current, registry.EXPAND_SZ, f.readErr
}

func (f *residualEnvironmentFixture) DeleteValue(string) error {
	f.deleted = true
	return nil
}

func TestWindowsResidualCleanRechecksEnvironmentValue(t *testing.T) {
	const original = "C:\\Example\\bin"
	scanned := sha256.Sum256([]byte(original))
	for _, tc := range []struct {
		name       string
		current    string
		readErr    error
		wantDelete bool
	}{
		{name: "unchanged", current: original, wantDelete: true},
		{name: "foreign path added", current: original + ";D:\\Other\\bin"},
		{name: "unreadable", current: original, readErr: windows.ERROR_ACCESS_DENIED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := &residualEnvironmentFixture{current: tc.current, readErr: tc.readErr}
			err := deleteWindowsEnvironmentValue(key, "EXAMPLE_TOOLS", scanned)
			if key.deleted != tc.wantDelete || (err == nil) != tc.wantDelete {
				t.Fatalf("delete=%v err=%v, want delete=%v", key.deleted, err, tc.wantDelete)
			}
		})
	}
	r := WindowsResidualCleanAdapter{Context: context.Background()}
	if err := r.DeleteUserEnvironmentValue("EXAMPLE_TOOLS", [sha256.Size]byte{}); err == nil || err.Error() != "Missing scan evidence for Windows environment variable" {
		t.Fatalf("environment deletion with no scan evidence: %v", err)
	}
}

// Cancellation must return before any native observation or mutation. These
// contracts are safe to run on a real Windows host without creating registry data.
func TestWindowsResidualCleanCancelledAdapter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := WindowsResidualCleanAdapter{Context: ctx}
	if len(r.PendingRenameWords()) != 0 {
		t.Fatal("cancelled pending observation")
	}
	for _, err := range []error{
		r.DeleteRegistry("HKLM", `SOFTWARE\Fixture`, "", false),
		r.DeleteRegistry("HKCU", `Environment`, "Fixture", true),
		r.DeleteTask(`\Fixture`), r.StopService("Fixture"),
		r.TerminateUnder([]string{`C:\Fixture`}, func(string) bool { t.Fatal("cancelled termination"); return true }),
		r.MoveToTrash(`C:\Fixture`),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled native call: %v", err)
		}
	}
	if absent, known := r.RegistryAbsent("HKLM", `SOFTWARE\Fixture`, "", false); absent || known {
		t.Fatal("cancelled registry observation authorized deletion")
	}
	if absent, known := r.TaskAbsent(`\Fixture`); absent || known {
		t.Fatal("cancelled task observation reported absence")
	}
}

func TestWindowsResidualCleanViewAndNativeAbsence(t *testing.T) {
	r := WindowsResidualCleanAdapter{Context: context.Background()}
	for root, want := range map[string]uint32{"HKLM": registry.WOW64_64KEY, "HKLM32": registry.WOW64_32KEY} {
		h, view, err := r.registryView(root)
		if err != nil || h != registry.LOCAL_MACHINE || view != want {
			t.Fatalf("wrong view for %s: %v %x %v", root, h, view, err)
		}
	}
	for _, err := range []error{windows.ERROR_FILE_NOT_FOUND, fmt.Errorf("wrapped: %w", windows.ERROR_PATH_NOT_FOUND)} {
		if absent, known := residualCleanRegistryAbsence(err); !absent || !known {
			t.Fatal("native absence lost", err)
		}
	}
	if absent, known := residualCleanRegistryAbsence(windows.ERROR_ACCESS_DENIED); absent || known {
		t.Fatal("access denied treated as absence")
	}
	if absent, known := residualCleanRegistryAbsence(nil); absent || !known {
		t.Fatal("existing target treated as absent")
	}
}

func TestWindowsResidualCleanInspectsHostSystemServiceReadOnly(t *testing.T) {
	r := WindowsResidualCleanAdapter{Context: context.Background()}
	for _, svc := range []string{"EventLog", "LicenseManager"} {
		serviceKey := `SYSTEM\CurrentControlSet\Services\` + svc
		err := checkProtectedWindowsService("HKLM", serviceKey, false, func(key string) (string, string, string, string, bool, error) {
			return r.inspectWindowsService("HKLM", key)
		})
		if err == nil {
			t.Fatalf("host system service %s was not recognized as protected", svc)
		}
	}
}

func TestWindowsResidualCleanServiceValueReadErrors(t *testing.T) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	const missingValue = "QuickCleanerMissingServiceImageFixture"
	if raw, expanded, err := readWindowsServiceImage(key, missingValue); raw != "" || expanded != "" || err != nil {
		t.Fatalf("absent service value = (%q, %q, %v)", raw, expanded, err)
	}

	withoutQuery, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		t.Fatal(err)
	}
	defer withoutQuery.Close()
	if _, _, err := readWindowsServiceImage(withoutQuery, missingValue); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("unreadable service value: got %v, want access denied", err)
	}
}
