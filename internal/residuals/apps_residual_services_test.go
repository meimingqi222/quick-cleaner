package residuals

import (
	"context"
	"encoding/json"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"testing"
)

func marshalLaunchServicePlist(t *testing.T, label, program, owner string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"Label":                       label,
		"ProgramArguments":            []string{program},
		"AssociatedBundleIdentifiers": []string{owner},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func macLaunchServiceFixture(t *testing.T) (macLaunchServiceRoots, string, string, string) {
	t.Helper()
	root := t.TempDir()
	roots := macLaunchServiceRoots{daemons: filepath.Join(root, "LaunchDaemons"), helpers: filepath.Join(root, "PrivilegedHelperTools")}
	owner := "io.github.clash-verge-rev.clash-verge-rev"
	label := owner + ".service"
	helper := filepath.Join(roots.helpers, label+".bundle")
	executable := filepath.Join(helper, "Contents", "MacOS", "clash-verge-service")
	sourceFixtureFile(t, executable, "service")
	plist := filepath.Join(roots.daemons, label+".plist")
	sourceFixtureFile(t, plist, marshalLaunchServicePlist(t, label, executable, owner))
	return roots, owner, label, helper
}

func TestMacLaunchServiceScanUsesExactAssociatedBundle(t *testing.T) {
	roots, owner, label, helper := macLaunchServiceFixture(t)
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	items, err := scanMacLaunchServicesIn(context.Background(), roots, map[string]struct{}{}, snapshot, os.ReadFile)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	item := items[0]
	if item.Kind.Type != ResidualLaunchService || item.Kind.Path != filepath.Join(roots.daemons, label+".plist") ||
		item.Kind.ServiceLabel != label || item.Kind.ServiceHelper != helper || item.Kind.BundleID != owner ||
		item.Source != ResidualLaunchDaemon || item.Confidence != Certain || !item.RequiresConfirmation ||
		item.Identity == nil || item.HelperIdentity == nil {
		t.Fatalf("service evidence=%+v", item)
	}
	if item.Kind.Operation().Native != core.LaunchService || item.Kind.Operation().Identifier != label || !ResidualNeedsAuthorization(item) {
		t.Fatalf("service operation=%+v", item.Kind.Operation())
	}
	if _, ok := item.Owner(); !ok || len(ResidualScanResult{Items: items}.DefaultSelection()) != 0 {
		t.Fatal("service must remain manually selected with its exact owner")
	}
	if item.Size() == 0 {
		t.Fatal("service helper size was not measured")
	}

	items, err = scanMacLaunchServicesIn(context.Background(), roots, map[string]struct{}{owner: {}}, snapshot, os.ReadFile)
	if err != nil || len(items) != 0 {
		t.Fatalf("live owner produced service residual: %+v %v", items, err)
	}
}

func TestMacLaunchServiceScanRejectsLooseOrMismatchedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, label, owner, component, program string
	}{
		{"owner mismatch", "com.example.App.service", "com.example.Other", "com.example.App.service", "com.example.App.service"},
		{"label outside owner", "com.example.App2.service", "com.example.App", "com.example.App.service", "com.example.App.service"},
		{"helper outside owner", "com.example.App.service", "com.example.App", "com.example.Other.bundle", "com.example.App.service"},
		{"program outside helpers", "com.example.App.service", "com.example.App", "com.example.App.service", "/tmp/evil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			roots := macLaunchServiceRoots{daemons: filepath.Join(root, "LaunchDaemons"), helpers: filepath.Join(root, "PrivilegedHelperTools")}
			helper := filepath.Join(roots.helpers, tc.component)
			executable := filepath.Join(helper, "Contents", "MacOS", "helper")
			sourceFixtureFile(t, executable, "service")
			program := executable
			if tc.program == "/tmp/evil" {
				program = tc.program
			}
			plist := filepath.Join(roots.daemons, tc.label+".plist")
			sourceFixtureFile(t, plist, marshalLaunchServicePlist(t, tc.label, program, tc.owner))
			snapshot, err := rules.CurrentRules()
			if err != nil {
				t.Fatal(err)
			}
			items, err := scanMacLaunchServicesIn(context.Background(), roots, map[string]struct{}{}, snapshot, os.ReadFile)
			if err != nil || len(items) != 0 {
				t.Fatalf("loose service accepted: %+v %v", items, err)
			}
		})
	}
}

func TestMacLaunchServiceCleanupRechecksFrozenEvidence(t *testing.T) {
	roots, _, _, _ := macLaunchServiceFixture(t)
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	items, err := scanMacLaunchServicesIn(context.Background(), roots, map[string]struct{}{}, snapshot, os.ReadFile)
	if err != nil || len(items) != 1 {
		t.Fatalf("fixture=%+v %v", items, err)
	}
	item := items[0]
	if !launchServiceCurrent(item, roots.helpers, os.ReadFile) {
		t.Fatal("fresh service evidence rejected")
	}
	called := false
	native := macResidualFixtureCleaner(t.TempDir())
	native.removeService = func(_ context.Context, got ResidualItem) cleaner.CleanResult {
		called = got.Kind.ServiceLabel == item.Kind.ServiceLabel
		return cleaner.CleanOK
	}
	report := cleanMacResidualsWith(context.Background(), []ResidualItem{item}, cleaner.NewCleanProgress(1, 0), nil, native)
	if !called || report.OK != 1 {
		t.Fatalf("service action not used: called=%v report=%+v", called, report)
	}

	sourceFixtureFile(t, item.Kind.Path, `{"Label":"com.example.replaced","AssociatedBundleIdentifiers":["com.example.replaced"]}`)
	if launchServiceCurrent(item, roots.helpers, os.ReadFile) {
		t.Fatal("replaced plist retained service authority")
	}
}
