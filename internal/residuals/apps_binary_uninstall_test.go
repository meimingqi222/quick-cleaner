package residuals

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func TestDockerBinaryUninstallerPolicyAndDataWarning(t *testing.T) {
	docker := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: "com.docker.docker"}
	if RequiresManualUninstall(docker) {
		t.Fatal("Docker Desktop should use its signed official binary uninstaller, not manual-only guidance")
	}
	if !UninstallDeletesUserData(docker) {
		t.Fatal("Docker Desktop official uninstaller deletes local VM/container data and must warn before uninstall")
	}
	spec := ReviewedBinaryUninstaller("com.docker.docker")
	if spec == nil || spec.Binary != "Contents/MacOS/uninstall" || spec.TeamID != "9BNSXJN65R" || spec.Elevated || spec.PreservesUserData || !spec.TrashBundleAfter {
		t.Fatalf("unexpected Docker binary uninstaller spec: %+v", spec)
	}
	spec.Arguments = append(spec.Arguments, "--mutated")
	if current := ReviewedBinaryUninstaller("com.docker.docker"); len(current.Arguments) != 0 {
		t.Fatalf("mutating returned binary uninstaller mutated bundled policy: %+v", current.Arguments)
	}
	if ReviewedBinaryUninstaller("com.docker.docker.other") != nil {
		t.Fatal("binary uninstaller matched non-exact bundle ID")
	}
	teamOut := []byte("Executable=/Applications/Docker.app/Contents/MacOS/uninstall\nIdentifier=uninstall\nTeamIdentifier=9BNSXJN65R\n")
	if got := parseCodesignTeamID(teamOut); got != "9BNSXJN65R" {
		t.Fatalf("parseCodesignTeamID = %q, want 9BNSXJN65R", got)
	}
}

func TestReviewedBinaryUninstallerVerifiesSignatureAndTrashesAfterSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS bundle executable mode and symlink fixture")
	}
	makeBundle := func(t *testing.T) (bundle, binPath string) {
		t.Helper()
		root := t.TempDir()
		bundle = filepath.Join(root, "Docker.app")
		binPath = filepath.Join(bundle, "Contents", "MacOS", "uninstall")
		plist := filepath.Join(bundle, "Contents", "Info.plist")
		if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plist, []byte("<plist/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return bundle, binPath
	}
	spec := *ReviewedBinaryUninstaller("com.docker.docker")
	meta := func(string) (*string, *string) {
		id := spec.BundleID
		return &id, nil
	}

	t.Run("success-trashes-remaining-bundle", func(t *testing.T) {
		bundle, binPath := makeBundle(t)
		app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bundle}
		var verified, executed, trashed bool
		err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
			func(b, bin, team string) error {
				verified = b == bundle && bin == binPath && team == "9BNSXJN65R"
				return nil
			},
			func(bin string, got rules.BinaryUninstaller, _ string) error {
				executed = bin == binPath && !got.Elevated
				// Official Docker uninstall removes system services/data but leaves Docker.app intact.
				return nil
			},
			func(path string) error {
				trashed = path == bundle
				return os.RemoveAll(path)
			},
		)
		if err != nil {
			t.Fatalf("expected reviewed binary uninstall to succeed: %v", err)
		}
		if !verified || !executed || !trashed {
			t.Fatalf("expected verify/execute/trash sequence, got verified=%v executed=%v trashed=%v", verified, executed, trashed)
		}
		if _, err := os.Lstat(bundle); !os.IsNotExist(err) {
			t.Fatal("bundle still exists after uninstall")
		}
	})

	t.Run("signature-failure-refuses-execution-and-trash", func(t *testing.T) {
		bundle, _ := makeBundle(t)
		app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bundle}
		executed, trashed := false, false
		err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
			func(string, string, string) error { return errors.New("team mismatch") },
			func(string, rules.BinaryUninstaller, string) error { executed = true; return nil },
			func(string) error { trashed = true; return nil },
		)
		if err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("expected signature verification error, got %v", err)
		}
		if executed || trashed {
			t.Fatalf("signature failure must not execute or trash: executed=%v trashed=%v", executed, trashed)
		}
		if _, err := os.Stat(bundle); err != nil {
			t.Fatal("bundle was deleted on signature failure")
		}
	})

	t.Run("official-failure-never-falls-back-to-trash", func(t *testing.T) {
		bundle, _ := makeBundle(t)
		app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bundle}
		trashed := false
		err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
			func(string, string, string) error { return nil },
			func(string, rules.BinaryUninstaller, string) error { return errors.New("user cancelled") },
			func(string) error { trashed = true; return os.RemoveAll(bundle) },
		)
		if err == nil {
			t.Fatal("expected official uninstall failure to propagate")
		}
		if trashed {
			t.Fatal("official uninstall failure must never fall back to trashing the bundle")
		}
		if _, err := os.Stat(bundle); err != nil {
			t.Fatal("bundle was deleted after official uninstall failed")
		}
	})

	t.Run("symlink-binary-rejected", func(t *testing.T) {
		bundle, binPath := makeBundle(t)
		outside := filepath.Join(t.TempDir(), "fake-uninstall")
		if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(binPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, binPath); err != nil {
			t.Fatal(err)
		}
		app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bundle}
		err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
			func(string, string, string) error { return nil },
			func(string, rules.BinaryUninstaller, string) error { t.Fatal("symlink binary executed"); return nil },
			func(string) error { t.Fatal("symlink binary trashed bundle"); return nil },
		)
		if err == nil {
			t.Fatal("expected symlink binary outside bundle to be rejected")
		}
	})

	t.Run("zero-error-trash-still-requires-bundle-absence", func(t *testing.T) {
		bundle, _ := makeBundle(t)
		app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bundle}
		err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
			func(string, string, string) error { return nil },
			func(string, rules.BinaryUninstaller, string) error { return nil },
			func(string) error { return nil },
		)
		if err == nil {
			t.Fatal("uninstall must fail when bundle still exists after trash returns nil")
		}
	})

	t.Run("system-volume-and-non-app-rejected", func(t *testing.T) {
		for _, bad := range []string{"/System/Applications/Safari.app", "/Applications"} {
			bad := bad
			app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &bad}
			err := runReviewedBinaryIn(app, spec, t.TempDir(), meta,
				func(string, string, string) error { return nil },
				func(string, rules.BinaryUninstaller, string) error {
					t.Fatalf("must not execute for %s", bad)
					return nil
				},
				func(string) error { t.Fatalf("must not trash %s", bad); return nil },
			)
			if err == nil {
				t.Fatalf("expected %s to be rejected", bad)
			}
		}
	})
}

// Verifies the real preflight path, Info.plist identity, confinement and
// Apple codesign checks against /Applications/Docker.app when installed,
// without executing the uninstaller or modifying the bundle.
func TestReviewedBinaryUninstallerPreflightMatchesRealApplicationsBundle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS /Applications/Docker.app preflight check")
	}
	location := "/Applications/Docker.app"
	if _, err := os.Stat(location); err != nil {
		t.Skip("Docker Desktop not installed at /Applications/Docker.app")
	}
	spec := *ReviewedBinaryUninstaller("com.docker.docker")
	app := InstalledApp{RegistryRoot: AppHKCU, RegistrySubpath: spec.BundleID, InstallLocation: &location}
	home, ok := platform.UserHome()
	if !ok {
		t.Fatal("UserHome unavailable")
	}
	stopSentinel := errors.New("preflight-passed-stop-before-exec")
	err := runReviewedBinaryIn(app, spec, home, platform.ReadBundleMetadata, verifySignedAppBinary,
		func(binary string, got rules.BinaryUninstaller, gotHome string) error {
			wantBin := filepath.Join(location, "Contents", "MacOS", "uninstall")
			if binary != wantBin || gotHome != home || got.Elevated {
				t.Fatalf("unexpected execution args: binary=%q home=%q spec=%+v", binary, gotHome, got)
			}
			return stopSentinel
		},
		func(string) error {
			t.Fatal("must not trash when execution stops")
			return nil
		},
	)
	if !errors.Is(err, stopSentinel) {
		t.Fatalf("real /Applications/Docker.app failed preflight before execution: %v", err)
	}
}

func TestRuleValidationRejectsBadBinaryUninstaller(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec rules.BinaryUninstaller
		list []string
	}{
		{"bad-team", rules.BinaryUninstaller{BundleID: "com.example.bad", Binary: "Contents/MacOS/uninstall", TeamID: "bad-team"}, nil},
		{"outside-contents", rules.BinaryUninstaller{BundleID: "com.example.bad", Binary: "MacOS/uninstall", TeamID: "9BNSXJN65R"}, nil},
		{"overlap-manual", rules.BinaryUninstaller{BundleID: "com.example.bad", Binary: "Contents/MacOS/uninstall", TeamID: "9BNSXJN65R"}, []string{"com.example.bad"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := rules.RuleDefinition{
				ID:                 "residual-macos",
				Version:            6,
				Platform:           "macos",
				Lists:              map[string][]string{"manual_uninstall_bundle_ids": tc.list},
				BinaryUninstallers: []rules.BinaryUninstaller{tc.spec},
			}
			if err := rules.ValidateRuleDeclarations(&def); err == nil {
				t.Fatalf("%s: invalid binary uninstaller must be rejected", tc.name)
			}
		})
	}
}

func TestReviewedUninstallTrashesOnlyOriginalBundle(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "original.app")
	if err := os.Mkdir(original, 0755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(root, "Docker.app")
	if err := os.Mkdir(replacement, 0755); err != nil {
		t.Fatal(err)
	}
	called := false
	trash := func(string) error { called = true; return nil }
	if err := trashRemainingBundle(replacement, info, trash); err == nil || called {
		t.Fatalf("replacement must survive: error=%v trash called=%v", err, called)
	}
	if err := os.WriteFile(filepath.Join(original, "changed"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := trashRemainingBundle(original, info, trash); err != nil || !called {
		t.Fatal("original bundle with changed contents should reach Trash")
	}
	called = false
	if err := trashRemainingBundle(filepath.Join(root, "gone.app"), info, trash); err != nil || called {
		t.Fatal("already absent bundle should succeed without Trash")
	}
}
