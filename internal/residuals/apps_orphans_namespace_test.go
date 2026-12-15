package residuals

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Tool/runtime namespaces (a JVM launcher identity, a CLI such as Biome) are
// reverse-DNS names that never own an app bundle. They must not become
// "uninstalled app" candidates in any orphan root, not just the two paths that
// happened to show up in one screenshot.
func TestOrphanScanExcludesDeclaredToolNamespacesInEveryRoot(t *testing.T) {
	home := t.TempDir()
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{
		"Caches/net.java.openjdk.java/data",
		"HTTPStorages/net.java.openjdk.java/data",
		"WebKit/net.java.openjdk.java/data",
		"Logs/net.java.openjdk.java/data",
		"Preferences/net.java.openjdk.java.plist",
		"Caches/com.jetbrains.jbr.java/data",
		"Saved Application State/dev.biomejs.biome.savedState/data",
		// Counterexamples: a shared vendor prefix is not a tool namespace, so
		// real products under com.google/com.jetbrains stay reportable.
		"Caches/com.google.Chrome/data",
		"Caches/com.jetbrains.intellij/data",
		"Caches/dev.other.tool/data",
	} {
		sourceFixtureFile(t, filepath.Join(home, "Library", filepath.FromSlash(relative)), "fixture")
	}
	result, err := scanOrphanResidualsIn(context.Background(), home, map[string]struct{}{}, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range result.Items {
		names = append(names, filepath.Base(item.Kind.Path))
	}
	want := []string{"com.google.Chrome", "com.jetbrains.intellij", "dev.other.tool"}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("names=%q want=%q", names, want)
	}
}

// The same namespace declaration fences the launch-service pass: a daemon whose
// owner is a tool namespace is not an uninstalled app's service.
func TestOrphanLaunchServiceSkipsToolNamespaceOwner(t *testing.T) {
	root := t.TempDir()
	roots := macLaunchServiceRoots{daemons: filepath.Join(root, "LaunchDaemons"), helpers: filepath.Join(root, "Helpers")}
	owner := "dev.biomejs.biome"
	label := owner + ".service"
	executable := filepath.Join(roots.helpers, label+".bundle", "Contents", "MacOS", "tool")
	sourceFixtureFile(t, executable, "tool")
	plist := filepath.Join(roots.daemons, label+".plist")
	sourceFixtureFile(t, plist, marshalLaunchServicePlist(t, label, executable, owner))
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	items, err := scanMacLaunchServicesIn(context.Background(), roots, map[string]struct{}{}, snapshot, os.ReadFile)
	if err != nil || len(items) != 0 {
		t.Fatalf("tool namespace owner produced a service residual: %+v err=%v", items, err)
	}
}
