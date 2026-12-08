//go:build !windows

package platform

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func launchServiceFixture(t *testing.T) (daemons, helpers, label, plist, helper string) {
	t.Helper()
	root := t.TempDir()
	daemons, helpers = filepath.Join(root, "LaunchDaemons"), filepath.Join(root, "PrivilegedHelperTools")
	label = "com.example.App.service"
	plist = filepath.Join(daemons, label+".plist")
	helper = filepath.Join(helpers, label+".bundle")
	if err := os.MkdirAll(daemons, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(helper, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helper, "service"), []byte("service"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("plist"), 0600); err != nil {
		t.Fatal(err)
	}
	return daemons, helpers, label, plist, helper
}

func TestResidualLaunchServiceRemovalUsesLabelAndVerifiesBothPaths(t *testing.T) {
	for _, root := range []bool{false, true} {
		t.Run(map[bool]string{false: "authorized", true: "root"}[root], func(t *testing.T) {
			daemons, helpers, label, plist, helper := launchServiceFixture(t)
			var receipt residualCommandReceipt
			run := func(_ context.Context, cmd *exec.Cmd, _ time.Duration) (ProcessResult, bool) {
				receipt = residualCommandReceipt{Args: cmd.Args, Stdin: ""}
				if cmd.Stdin != nil {
					b, _ := io.ReadAll(cmd.Stdin)
					receipt.Stdin = string(b)
				}
				_ = os.Remove(plist)
				_ = os.RemoveAll(helper)
				return ProcessResult{OK: true}, true
			}
			if !removePrivilegedLaunchService(context.Background(), daemons, helpers, label, "com.example.App", plist, helper, residualElevationOps{root: root, uid: 501, run: run}) {
				t.Fatal("reviewed service was not removed")
			}
			if root {
				want := []string{"/bin/sh", "-c", residualLaunchServiceRootScript, "sh", label, plist, helper}
				if !reflect.DeepEqual(receipt.Args, want) || receipt.Stdin != "" {
					t.Fatalf("root command=%q stdin=%q", receipt.Args, receipt.Stdin)
				}
				return
			}
			want := []string{"/usr/bin/osascript", "-", label, plist, helper}
			if !reflect.DeepEqual(receipt.Args, want) || receipt.Stdin != residualLaunchServiceRemoveScript {
				t.Fatalf("authorized command=%q stdin=%q", receipt.Args, receipt.Stdin)
			}
			if !strings.Contains(residualLaunchServiceRemoveScript, "bootout") || !strings.Contains(residualLaunchServiceRemoveScript, "quoted form") {
				t.Fatal("service script lost bootout or quoting")
			}
		})
	}
}

func TestResidualLaunchServiceRemovalRejectsUnreviewedPaths(t *testing.T) {
	daemons, helpers, label, plist, helper := launchServiceFixture(t)
	run := func(context.Context, *exec.Cmd, time.Duration) (ProcessResult, bool) {
		t.Fatal("unreviewed service executed")
		return ProcessResult{}, false
	}
	otherHelper := filepath.Join(helpers, "com.example.Other.bundle")
	if err := os.MkdirAll(otherHelper, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, daemons, helpers, label, owner, plist, helper string
	}{
		{"wrong daemon root", filepath.Dir(daemons), helpers, label, "com.example.App", plist, helper},
		{"wrong helper root", daemons, filepath.Dir(helpers), label, "com.example.App", plist, helper},
		{"wrong label", daemons, helpers, "com.example.Other.service", "com.example.App", plist, helper},
		{"wrong plist name", daemons, helpers, label, "com.example.App", filepath.Join(daemons, "other.plist"), helper},
		{"helper not bundle", daemons, helpers, label, "com.example.App", plist, filepath.Join(helpers, "other")},
		{"helper outside owner", daemons, helpers, label, "com.example.App", plist, otherHelper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if removePrivilegedLaunchService(context.Background(), tc.daemons, tc.helpers, tc.label, tc.owner, tc.plist, tc.helper, residualElevationOps{run: run}) {
				t.Fatal("unreviewed service accepted")
			}
		})
	}
	if err := os.RemoveAll(helper); err != nil {
		t.Fatal(err)
	}
	if removePrivilegedLaunchService(context.Background(), daemons, helpers, label, "com.example.App", plist, helper, residualElevationOps{run: run}) {
		t.Fatal("missing helper accepted")
	}
}
