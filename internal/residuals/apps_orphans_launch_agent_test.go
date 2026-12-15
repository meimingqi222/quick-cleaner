package residuals

import (
	"context"
	"encoding/json"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestOrphanLaunchAgentRequiresMissingExecutable(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	agents := filepath.Join(home, "Library", "LaunchAgents")
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}

	liveBin := filepath.Join(root, "bin", "bwgate")
	sourceFixtureFile(t, liveBin, "binary")
	trashedBin := filepath.Join(home, ".Trash", "Old.app", "Contents", "MacOS", "Old")
	sourceFixtureFile(t, trashedBin, "binary")
	missingBin := filepath.Join(root, "bin", "removed-tool")

	writePlist := func(name string, payload any) string {
		t.Helper()
		path := filepath.Join(agents, name)
		var content string
		switch v := payload.(type) {
		case string:
			content = v
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			content = string(raw)
		}
		sourceFixtureFile(t, path, content)
		return path
	}

	// Live CLI daemon (e.g. bwgate): not an .app bundle, but executable exists.
	writePlist("com.bwgate.daemon.plist", map[string]any{
		"Label":            "com.bwgate.daemon",
		"ProgramArguments": []string{liveBin, "daemon", "--foreground"},
	})
	// Gone executable: genuine orphan LaunchAgent.
	gonePath := writePlist("com.gone.daemon.plist", map[string]any{
		"Label":            "com.gone.daemon",
		"ProgramArguments": []string{missingBin, "--run"},
	})
	// Executable only exists inside ~/.Trash: genuine orphan LaunchAgent.
	writePlist("com.trashed.agent.plist", map[string]any{
		"Label":   "com.trashed.agent",
		"Program": trashedBin,
	})
	// Relative command: cannot prove missing, must fail closed.
	writePlist("com.relative.agent.plist", map[string]any{
		"Label":   "com.relative.agent",
		"Program": "bwgate",
	})
	// Empty stub plist: no executable evidence, must fail closed.
	writePlist("com.stub.agent.plist", map[string]any{})
	// Malformed plist: unreadable/unparseable, must fail closed.
	writePlist("com.malformed.agent.plist", "not json")
	// Associated with an installed app (single string form): must be excluded.
	writePlist("com.other.helper-str.plist", map[string]any{
		"Label":                       "com.other.helper-str",
		"Program":                     missingBin,
		"AssociatedBundleIdentifiers": "com.alive.App",
	})
	// Associated with an installed app (array form): must be excluded.
	writePlist("com.other.helper-arr.plist", map[string]any{
		"Label":                       "com.other.helper-arr",
		"Program":                     missingBin,
		"AssociatedBundleIdentifiers": []string{"com.alive.App"},
	})
	// Associated with a gone app: reported under the explicit associated owner.
	writePlist("com.other.gone.plist", map[string]any{
		"Label":                       "com.other.gone",
		"Program":                     missingBin,
		"AssociatedBundleIdentifiers": "com.removed.App",
	})
	if runtime.GOOS != "windows" {
		// Unmounted external volume: cannot prove missing, must fail closed.
		writePlist("com.external.agent.plist", map[string]any{
			"Label":   "com.external.agent",
			"Program": "/Volumes/QuickCleanerUnmountedTestVolume/App.app/Contents/MacOS/App",
		})
	}

	installed := lowerBundleIDs(map[string]struct{}{"com.alive.App": {}})
	result, err := scanOrphanResidualsWith(context.Background(), home, installed, snapshot, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	var names []string
	for _, item := range result.Items {
		base := filepath.Base(item.Kind.Path)
		names = append(names, base)
		owner, ok := item.Owner()
		if !ok {
			t.Fatalf("missing owner for %s", base)
		}
		got[base] = owner
	}
	slices.Sort(names)
	want := []string{"com.gone.daemon.plist", "com.other.gone.plist", "com.trashed.agent.plist"}
	if !slices.Equal(names, want) {
		t.Fatalf("names=%q want=%q", names, want)
	}
	if got["com.gone.daemon.plist"] != "com.gone.daemon" ||
		got["com.trashed.agent.plist"] != "com.trashed.agent" ||
		got["com.other.gone.plist"] != "com.removed.app" {
		t.Fatalf("unexpected owners: %+v", got)
	}

	// Pre-clean recheck gate: reinstalling the CLI executable blocks cleanup.
	definition := snapshot.Definition("residual-macos")
	var goneItem ResidualItem
	for _, item := range result.Items {
		if item.Kind.Path == gonePath {
			goneItem = item
			break
		}
	}
	if !orphanOwnersGoneWith([]ResidualItem{goneItem}, home, installed, definition, os.ReadFile) {
		t.Fatal("missing executable launch agent was refused before reinstall")
	}
	sourceFixtureFile(t, missingBin, "reinstalled")
	if orphanOwnersGoneWith([]ResidualItem{goneItem}, home, installed, definition, os.ReadFile) {
		t.Fatal("reinstalled CLI executable did not block launch agent cleanup")
	}
}
