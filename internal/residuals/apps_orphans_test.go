package residuals

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOrphanResidualScanKeepsLiveFamiliesAndRejectsFilenameNoise(t *testing.T) {
	home := t.TempDir()
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{
		"HTTPStorages/com.gone.product.enterprise/localstorage", "Logs/com.gone.Widget/data",
		"Saved Application State/org.cindori.Sensei.savedState/data", "Preferences/com.gone.application.plist",
		"Preferences/ByHost/com.foo.Bar.5E9D1F0A-1B2C-3D4E-5F60-123456789ABC.plist",
		"WebKit/cenmrev.V2RayX/data", "Caches/warp.log.old.0", "Caches/main.kts.compiled.cache",
		"Caches/.com.raycast.macos.backups", "HTTPStorages/com.apple.akd/data",
		"Caches/systemgroup.com.apple.notes/data", "Preferences/com.alive.Vendor.plist",
		"HTTPStorages/com.alive.Vendor.helper/data", "LaunchAgents/com.docker.vmnetd.plist",
		"Caches/com.google/data", "Caches/cn.trae.app.helper.gpu/data",
		"Caches/net.java.openjdk.java/data", "HTTPStorages/net.java.openjdk.java/data",
		"Caches/dev.biomejs.biome/data",
		"Containers/com.gone.private/database", "Group Containers/com.gone.private/database",
	} {
		sourceFixtureFile(t, filepath.Join(home, "Library", filepath.FromSlash(relative)), "fixture")
	}
	installed := lowerBundleIDs(map[string]struct{}{"com.alive.Vendor": {}, "com.docker.docker": {}, "com.google.Chrome": {}, "cn.trae.app": {}})
	result, err := scanOrphanResidualsIn(context.Background(), home, installed, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range result.Items {
		names = append(names, filepath.Base(item.Kind.Path))
		if item.Identity == nil || item.Rule == nil || item.Confidence != Possible || !item.RequiresConfirmation {
			t.Fatalf("missing evidence/manual gate: %+v", item)
		}
		if _, ok := item.Owner(); !ok {
			t.Fatal("missing exact owner")
		}
	}
	want := []string{"com.gone.product.enterprise", "com.gone.Widget", "org.cindori.Sensei.savedState", "com.gone.application.plist", "com.foo.Bar.5E9D1F0A-1B2C-3D4E-5F60-123456789ABC.plist", "cenmrev.V2RayX"}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("names=%q want=%q", names, want)
	}
	if result.Scope != ResidualScopeOrphanLeftovers || len(result.DefaultSelection()) != 0 || result.TotalFileSize == 0 {
		t.Fatalf("scan semantics=%+v", result)
	}
	if !slices.IsSortedFunc(result.Items, func(a, b ResidualItem) int {
		if a.Size() > b.Size() {
			return -1
		}
		if a.Size() < b.Size() {
			return 1
		}
		return 0
	}) {
		t.Fatal("not descending by allocated size")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scanOrphanResidualsIn(ctx, home, installed, snapshot); err == nil {
		t.Fatal("cancelled scan accepted")
	}
	if _, err := os.Stat(filepath.Join(home, "Library", "Containers", "com.gone.private", "database")); err != nil {
		t.Fatal("scan mutated data", err)
	}
}

func TestOrphanClassificationRequiresExactRemovedOwnerAndFreshWholeBatchGate(t *testing.T) {
	item := func(id string, size uint64) ResidualItem {
		return PossibleResidual(ResidualKind{Type: ResidualFile, Path: filepath.Join(t.TempDir(), id), Bytes: size}, ResidualCacheDir).ForBundle(id)
	}
	result := ResidualScanResult{Items: []ResidualItem{item("org.webkit.playwright", 3), item("com.mitchellh.ghostty", 5), item("com.mitchellh.other", 7), item("com.hackemist.sdimagecache", 11)}}
	classifyOrphanEvidence(&result, map[string]struct{}{"org.webkit.playwright": {}}, map[string]struct{}{"com.mitchellh.ghostty": {}})
	if len(result.Items) != 3 || result.TotalFileSize != 23 || result.Items[0].Confidence != Certain || result.Items[1].Confidence != Possible || len(result.DefaultSelection()) != 0 {
		t.Fatalf("classification=%+v", result)
	}
	if !orphanOwnersGone(result.Items, map[string]struct{}{}) {
		t.Fatal("known absent owners refused")
	}
	if orphanOwnersGone(result.Items, map[string]struct{}{"com.mitchellh.ghostty": {}}) {
		t.Fatal("reinstalled owner did not block entire batch")
	}
	unknown := result.Items[0]
	unknown.OwnerBundleID = nil
	if orphanOwnersGone([]ResidualItem{result.Items[1], unknown}, nil) || orphanOwnersGone(nil, nil) {
		t.Fatal("unknown or empty selection accepted")
	}
	classifyOrphanEvidence(&result, map[string]struct{}{"com.mitchellh.ghostty": {}}, map[string]struct{}{"com.mitchellh.ghostty": {}})
	if len(result.Items) != 1 || result.Items[0].OwnerBundleID == nil || *result.Items[0].OwnerBundleID != "com.hackemist.sdimagecache" {
		t.Fatal("live vendor did not suppress siblings despite trashed copy", result.Items)
	}
}

// review_dirs 声明的共享 SDK 父目录不归任何应用：孤儿扫描只按子项的 Bundle ID
// 归因，父目录本身绝不能成为残留目标（P31）。
func TestOrphanScanAttributesSharedSDKParentsByChildOnly(t *testing.T) {
	home := t.TempDir()
	snapshot, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{
		"Caches/com.plausiblelabs.crashreporter.data/com.gone.App/live.plcrash",
		"Caches/com.plausiblelabs.crashreporter.data/com.alive.Vendor/x",
		"Caches/com.hackemist.SDImageCache/default/0a1b2c3d",
		"Caches/com.hackemist.SDImageCache/com.gone.Namespace/image",
		"Caches/com.github.wasilibs/wazero-v1.12.0-arm64-darwin/hash",
		"Caches/com.github.wasilibs/com.gone.Namespace/hash",
		"Caches/com.crashlytics.data/com.gone.Other/x",
		"Application Support/com.bugsnag.Bugsnag/com.gone.App/x",
		"Caches/com.gone.Plain/x",
	} {
		sourceFixtureFile(t, filepath.Join(home, "Library", filepath.FromSlash(relative)), "fixture")
	}
	installed := lowerBundleIDs(map[string]struct{}{"com.alive.Vendor": {}})
	result, err := scanOrphanResidualsIn(context.Background(), home, installed, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(home, "Library")
	rel := func(path string) string {
		t.Helper()
		out, err := filepath.Rel(library, path)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(out)
	}
	byPath := map[string]ResidualItem{}
	var paths []string
	for _, item := range result.Items {
		byPath[rel(item.Kind.Path)] = item
		paths = append(paths, rel(item.Kind.Path))
		if item.Confidence != Possible || !item.RequiresConfirmation || item.Rule == nil {
			t.Fatalf("missing orphan evidence: %+v", item)
		}
		if _, ok := item.Owner(); !ok {
			t.Fatalf("missing exact owner: %+v", item)
		}
	}
	slices.Sort(paths)
	want := []string{
		"Application Support/com.bugsnag.Bugsnag/com.gone.App",
		"Caches/com.crashlytics.data/com.gone.Other",
		"Caches/com.gone.Plain",
		"Caches/com.plausiblelabs.crashreporter.data/com.gone.App",
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths=%q want=%q", paths, want)
	}
	for path, source := range map[string]ResidualSource{
		"Application Support/com.bugsnag.Bugsnag/com.gone.App":     ResidualAppSupportDir,
		"Caches/com.crashlytics.data/com.gone.Other":               ResidualCacheDir,
		"Caches/com.gone.Plain":                                    ResidualCacheDir,
		"Caches/com.plausiblelabs.crashreporter.data/com.gone.App": ResidualCacheDir,
	} {
		item, ok := byPath[path]
		if !ok {
			t.Fatalf("missing item %s", path)
		}
		if item.Source != source {
			t.Fatalf("%s source=%s want=%s", path, item.Source, source)
		}
	}
	for path, owner := range map[string]string{
		"Application Support/com.bugsnag.Bugsnag/com.gone.App":     "com.gone.app",
		"Caches/com.crashlytics.data/com.gone.Other":               "com.gone.other",
		"Caches/com.gone.Plain":                                    "com.gone.plain",
		"Caches/com.plausiblelabs.crashreporter.data/com.gone.App": "com.gone.app",
	} {
		item, ok := byPath[path]
		if !ok {
			t.Fatalf("missing item %s", path)
		}
		id, _ := item.Owner()
		if id != owner {
			t.Fatalf("%s owner=%q want=%q", path, id, owner)
		}
	}
	definition := snapshot.Definition("residual-macos")
	for _, row := range definition.Locations["review_dirs"] {
		for _, item := range result.Items {
			if strings.EqualFold(rel(item.Kind.Path), filepath.ToSlash(row.Path)) {
				t.Fatalf("shared parent %s became an orphan target", row.Path)
			}
		}
	}
	for _, item := range result.Items {
		p := strings.ToLower(rel(item.Kind.Path))
		if p == "caches/com.hackemist.sdimagecache" || strings.HasPrefix(p, "caches/com.hackemist.sdimagecache/") {
			t.Fatalf("SDImageCache entry leaked into orphans: %s", p)
		}
	}
}
