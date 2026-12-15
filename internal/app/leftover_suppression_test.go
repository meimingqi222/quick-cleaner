//go:build darwin

package app

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

func orphanFixture(id, path string, size uint64) residuals.ResidualItem {
	item := residuals.PossibleResidual(residuals.ResidualKind{Type: residuals.ResidualDirectory, Path: path}, residuals.ResidualCacheDir).ForBundle(id)
	item.Kind.Bytes = size
	return item
}

// The batch identity must ignore ordering and byte-size drift. A rescan that
// merely writes more data into the same candidate paths must keep the user's
// existing selection and suppression state.
func TestOrphanBatchFingerprintIsStableForSameOwnersAndPaths(t *testing.T) {
	first := []residuals.ResidualItem{
		orphanFixture("com.example.b", "/Library/Caches/B", 20),
		orphanFixture("com.example.a", "/Library/Caches/A", 10),
	}
	reordered := []residuals.ResidualItem{first[1], first[0]}
	reordered[0].Kind.Bytes = 999
	grown := []residuals.ResidualItem{
		orphanFixture("COM.EXAMPLE.B", "/LIBRARY/CACHES/B", 40),
		orphanFixture("com.example.a", "/Library/Caches/A", 10),
	}
	if got, want := orphanBatchFingerprint(reordered), orphanBatchFingerprint(first); got != want {
		t.Fatalf("reorder/size changed fingerprint: %q != %q", got, want)
	}
	if got, want := orphanBatchFingerprint(grown), orphanBatchFingerprint(first); got != want {
		t.Fatalf("case drift changed fingerprint: %q != %q", got, want)
	}
	changed := []residuals.ResidualItem{first[0], orphanFixture("com.example.c", "/Library/Caches/C", 10)}
	if orphanBatchFingerprint(changed) == orphanBatchFingerprint(first) {
		t.Fatal("different owner/path set kept the same fingerprint")
	}
}

// Zero-byte candidates carry no reclaimable value. They are folded into a
// count instead of becoming actionable rows that demand attention.
func TestSplitOrphanCandidatesFoldsEmptyItems(t *testing.T) {
	items := []residuals.ResidualItem{
		orphanFixture("com.example.a", "/Library/Caches/A", 10),
		orphanFixture("com.example.empty", "/Library/Caches/Empty", 0),
		orphanFixture("com.example.empty2", "/Library/Caches/Empty2", 0),
	}
	actionable, empty := splitOrphanCandidates(items)
	if empty != 2 || len(actionable) != 1 || actionable[0].Kind.Path != "/Library/Caches/A" {
		t.Fatalf("actionable=%v empty=%d", actionable, empty)
	}
}

func TestOrphanSuppressionSnoozeIgnoreAndRestore(t *testing.T) {
	r, _ := testRoot(t)
	fp := "fp-fixture"
	now := time.Unix(1_700_000_000, 0)
	var saved core.Settings
	r.save = func(s core.Settings) { saved = s }

	if r.orphanBatchBlocked(fp, now) {
		t.Fatal("fresh batch must not be suppressed")
	}
	r.setOrphanSnooze(fp, "Candidates", now.Add(24*time.Hour))
	if !r.orphanBatchBlocked(fp, now.Add(23*time.Hour)) {
		t.Fatal("snoozed batch reappeared before expiry")
	}
	if r.orphanBatchBlocked(fp, now.Add(25*time.Hour)) {
		t.Fatal("snooze never expired")
	}
	if saved.OrphanSuppressed[fp].SnoozedUntil != now.Add(24*time.Hour).Unix() {
		t.Fatalf("snooze not persisted: %+v", saved.OrphanSuppressed)
	}

	r.setOrphanIgnore(fp, "Candidates")
	if !r.orphanBatchBlocked(fp, now.Add(365*24*time.Hour)) {
		t.Fatal("ignored batch came back")
	}
	entries := r.suppressedOrphanBatches()
	if len(entries) != 1 || entries[0].Fingerprint != fp || entries[0].Label != "Candidates" || !entries[0].Ignored {
		t.Fatalf("restore list wrong: %+v", entries)
	}
	if !r.restoreOrphanBatch(fp) || r.orphanBatchBlocked(fp, now.Add(365*24*time.Hour)) {
		t.Fatal("restore did not clear suppression")
	}
	if len(r.suppressedOrphanBatches()) != 0 {
		t.Fatal("restored entry stayed in the list")
	}
}

// A background orphan sweep must never open the floating panel. It only
// refreshes the tray and Apps list; an observed uninstall still may alert.
func TestOrphanSweepNeverSurfacesFloatingAlert(t *testing.T) {
	r, q := testRoot(t)
	alerts := 0
	r.surfaceAlert = func() { alerts++ }
	item := orphanFixture("com.example.a", "/Library/Caches/A", 10)
	r.orphanScan = func(context.Context) (*residuals.ResidualScanResult, error) {
		return &residuals.ResidualScanResult{Scope: residuals.ResidualScopeOrphanLeftovers, Items: []residuals.ResidualItem{item}}, nil
	}
	r.orphanSweep()
	dispatchNext(t, q)
	if alerts != 0 {
		t.Fatalf("orphan sweep opened the floating alert %d times", alerts)
	}
	if len(r.trashLeftovers) != 1 || r.trashLeftovers[0].id != orphanRowID {
		t.Fatalf("orphan row missing: %+v", r.trashLeftovers)
	}
}

// An unchanged batch is refreshed in place: the selected rows survive the
// next sweep and the batch is not announced again.
func TestOrphanSweepKeepsSelectionForUnchangedBatch(t *testing.T) {
	r, q := testRoot(t)
	item := orphanFixture("com.example.a", "/Library/Caches/A", 10)
	r.orphanScan = func(context.Context) (*residuals.ResidualScanResult, error) {
		return &residuals.ResidualScanResult{Scope: residuals.ResidualScopeOrphanLeftovers, Items: []residuals.ResidualItem{item}}, nil
	}
	r.orphanSweep()
	dispatchNext(t, q)
	r.trashLeftovers[0].selected[0] = true
	r.orphanSweep()
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 1 {
		t.Fatalf("duplicate orphan rows: %+v", r.trashLeftovers)
	}
	if !r.trashLeftovers[0].selected[0] {
		t.Fatal("selection lost on an unchanged batch")
	}
}

// Ignored and snoozed batches never reappear in the tray inventory, even
// though the underlying candidates are still present on disk.
func TestOrphanSweepDropsSuppressedBatch(t *testing.T) {
	r, q := testRoot(t)
	item := orphanFixture("com.example.a", "/Library/Caches/A", 10)
	result := &residuals.ResidualScanResult{Scope: residuals.ResidualScopeOrphanLeftovers, Items: []residuals.ResidualItem{item}}
	fp := orphanBatchFingerprint(result.Items)
	r.setOrphanIgnore(fp, "Candidates")
	r.orphanScan = func(context.Context) (*residuals.ResidualScanResult, error) { return result, nil }
	r.orphanSweep()
	dispatchNext(t, q)
	if len(r.trashLeftovers) != 0 {
		t.Fatalf("ignored batch reappeared: %+v", r.trashLeftovers)
	}
}

func TestSuppressedSettingsJSONRoundTrip(t *testing.T) {
	text := `{"orphan_suppressed":{"abc":{"label":"Candidates","snoozed_until":1700000000,"ignored":false}}}`
	s := core.MergeSettingsJSON(text)
	if len(s.OrphanSuppressed) != 1 || s.OrphanSuppressed["abc"].Label != "Candidates" || s.OrphanSuppressed["abc"].SnoozedUntil != 1_700_000_000 || s.OrphanSuppressed["abc"].Ignored {
		t.Fatalf("suppression not loaded: %+v", s.OrphanSuppressed)
	}
	if got := core.MergeSettingsJSON(`{}`); !reflect.DeepEqual(got, core.DefaultSettings()) {
		t.Fatalf("legacy defaults changed: %+v", got)
	}
}

func TestFilterTopLevelWatchPathsDropsNestedBundleFiles(t *testing.T) {
	home := t.TempDir()
	trash := home + "/.Trash"
	apps := home + "/Applications"
	utilities := "/Applications/Utilities"
	if !slices.Contains(platform.MacAppWatchRoots(home), utilities) {
		t.Fatalf("MacAppWatchRoots omitted %s: %q", utilities, platform.MacAppWatchRoots(home))
	}
	roots := watchRootSet(append([]string{trash}, platform.MacAppWatchRoots(home)...))

	got := filterTopLevelWatchPaths(roots, []string{
		trash + "/WorkBuddy AI.app/Contents/Frameworks/Electron Framework.framework/Electron Framework",
		trash + "/WorkBuddy AI.app/Contents/Info.plist",
		apps + "/OrcaTerm.app/Contents/MacOS/OrcaTerm",
		utilities + "/Tool.app/Contents/Info.plist",
		trash + "/WorkBuddy AI.app",
		apps + "/OrcaTerm.app",
		utilities + "/Tool.app",
		trash,
	})
	want := []string{
		trash + "/WorkBuddy AI.app",
		apps + "/OrcaTerm.app",
		utilities + "/Tool.app",
		trash,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered=%q want=%q", got, want)
	}
}
