package residuals

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// Real-machine ground truth 2026-11-30: {148878BD-A2A5-4CF1-A103-2BA632F41953}
// packs to DB8788415A2A1FC41A30B26A234F9135 in UserData\S-1-5-18\Products.
func TestMSIPackedProductCodeMatchesInstallerGroundTruth(t *testing.T) {
	cases := map[string]string{
		"{148878BD-A2A5-4CF1-A103-2BA632F41953}": "DB8788415A2A1FC41A30B26A234F9135",
		"{BBC14CDE-03C5-4994-A83A-DA79F2DE1F8F}": "EDC41CBB5C3049948AA3AD972FEDF1F8",
		"{0BCC836F-0B28-4090-B58A-64883BAA3B2F}": "F638CCB082B009045BA84688B3AAB3F2",
	}
	for code, want := range cases {
		if got := MSIPackedProductCode(code); got != want {
			t.Errorf("MSIPackedProductCode(%s)=%s, want %s", code, got, want)
		}
	}
}

// The strip path exists only because the verified MSI path already failed with
// typed evidence. Without a recorded death, stripping registration would be
// exactly the silent file-delete fallback the suite design forbids.
func TestStripDeadMSIProductRefusesWithoutDeathEvidence(t *testing.T) {
	fake, ops := fakeStripOps()
	code := "{11111111-2222-3333-4444-555555555555}"
	fake.installed[code] = true
	fake.names[code] = "Microsoft Visual Studio 2012 Shell"
	fake.publishers[code] = "Microsoft Corporation"
	fake.versions[code] = "11.0.50727"
	err := stripDeadMSIProductWithStore(t.Context(), code, "microsoft-visual-studio-2012", ops, t.TempDir())
	var gate *SuiteStripGateError
	if !errors.As(err, &gate) {
		t.Fatalf("err=%v, want SuiteStripGateError — no evidence, no strip", err)
	}
	if len(fake.deleted) != 0 {
		t.Fatalf("deleted keys without evidence: %v", fake.deleted)
	}
}

func TestStripDeadMSIProductRemovesRegistrationAndVerifies(t *testing.T) {
	dir := t.TempDir()
	fake, ops := fakeStripOps()
	code := "{148878BD-A2A5-4CF1-A103-2BA632F41953}"
	fake.installed[code] = true
	fake.names[code] = "WCF Data Services Tools for Microsoft Visual Studio 2012"
	fake.publishers[code] = "Microsoft Corporation"
	fake.versions[code] = "5.0.50710.0"
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{
		SuiteID: "microsoft-visual-studio-2012", ProductCode: code,
		ProductName: "WCF Data Services Tools for Microsoft Visual Studio 2012",
		Kind:        "step", ExitCode: 0x643, Timestamp: time.Now().Format(time.RFC3339),
	})
	err := stripDeadMSIProductWithStore(t.Context(), code, "microsoft-visual-studio-2012", ops, dir)
	if err != nil {
		t.Fatal(err)
	}
	packed := MSIPackedProductCode(code)
	want := []string{
		`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData\S-1-5-18\Products\` + packed,
		`HKLM32\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\` + code,
		`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\` + code,
	}
	for _, key := range want {
		if !slices.Contains(fake.deleted, key) {
			t.Errorf("missing deletion of %s; deleted=%v", key, fake.deleted)
		}
	}
	// Component reverse-references stay untouched: they are shared with other
	// products and stripping them can break installations that still work.
	for _, key := range fake.deleted {
		if slices.Contains([]string{"Components"}, key) {
			t.Errorf("component key touched: %s", key)
		}
	}
}

// A product other generations still rely on must never reach the strip path,
// even if evidence was somehow recorded: the profile claim is revalidated
// against live facts at strip time.
func TestStripDeadMSIProductRevalidatesProfileClaim(t *testing.T) {
	dir := t.TempDir()
	fake, ops := fakeStripOps()
	code := "{22222222-2222-3333-4444-555555555555}"
	fake.installed[code] = true
	fake.names[code] = "Entity Framework 6.5.0 Tools  for Visual Studio 2022"
	fake.publishers[code] = "Microsoft Corporation"
	fake.versions[code] = "6.5.0.0"
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{
		SuiteID: "microsoft-visual-studio-2012", ProductCode: code,
		ProductName: "Entity Framework 6.5.0 Tools  for Visual Studio 2022",
		Kind:        "step", Timestamp: time.Now().Format(time.RFC3339),
	})
	err := stripDeadMSIProductWithStore(t.Context(), code, "microsoft-visual-studio-2012", ops, dir)
	var gate *SuiteStripGateError
	if !errors.As(err, &gate) {
		t.Fatalf("err=%v, want SuiteStripGateError — VS2022 tooling is not a VS2012 satellite", err)
	}
	if len(fake.deleted) != 0 {
		t.Fatalf("deleted keys for unclaimed product: %v", fake.deleted)
	}
}

type fakeStripOpsStruct struct {
	installed  map[string]bool
	names      map[string]string
	publishers map[string]string
	versions   map[string]string
	deleted    []string
}

func fakeStripOps() (*fakeStripOpsStruct, suiteStripOps) {
	fake := &fakeStripOpsStruct{installed: map[string]bool{}, names: map[string]string{}, publishers: map[string]string{}, versions: map[string]string{}}
	ops := suiteStripOps{
		deleteKey: func(root, path string) error {
			fake.deleted = append(fake.deleted, root+`\`+path)
			if strings.Contains(path, "UserData") {
				for code := range fake.installed {
					fake.installed[code] = false
				}
			}
			return nil
		},
		keyAbsent: func(root, path string) bool { return slices.Contains(fake.deleted, root+`\`+path) },
		installed: func(code string) bool { return fake.installed[code] },
		productFact: func(code string) (string, string, string, bool) {
			if !fake.installed[code] {
				return "", "", "", false
			}
			return fake.names[code], fake.publishers[code], fake.versions[code], true
		},
	}
	return fake, ops
}

// Absence is the goal, not the deletion act: 32-bit products have no 64-bit
// ARP key, so deletion targets can legitimately be missing. Tolerating that
// must not skip the end-state verification — registration absence is the gate.
func TestStripDeadMSIProductToleratesAlreadyAbsentKeys(t *testing.T) {
	dir := t.TempDir()
	fake, ops := fakeStripOps()
	code := "{148878BD-A2A5-4CF1-A103-2BA632F41953}"
	fake.installed[code] = true
	fake.names[code] = "WCF Data Services Tools for Microsoft Visual Studio 2012"
	fake.publishers[code] = "Microsoft Corporation"
	fake.versions[code] = "5.0.50710.0"
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{
		SuiteID: "microsoft-visual-studio-2012", ProductCode: code,
		ProductName: "WCF Data Services Tools for Microsoft Visual Studio 2012",
		Kind:        "step", ExitCode: 0x643, Timestamp: time.Now().Format(time.RFC3339),
	})
	absent := ops.keyAbsent
	ops.keyAbsent = func(root, path string) bool {
		return (root == "HKLM" && strings.Contains(path, "Uninstall")) || absent(root, path)
	}
	deletions := 0
	wrapped := ops.deleteKey
	ops.deleteKey = func(root, path string) error {
		deletions++
		if root == "HKLM" && strings.Contains(path, "Uninstall") {
			return errStripNotFoundForTest
		}
		return wrapped(root, path)
	}
	ops.notFound = func(err error) bool { return errors.Is(err, errStripNotFoundForTest) }
	if err := stripDeadMSIProductWithStore(t.Context(), code, "microsoft-visual-studio-2012", ops, dir); err != nil {
		t.Fatalf("err=%v, absent deletion targets must not fail the strip", err)
	}
	if deletions != 3 {
		t.Fatalf("deletions=%d, all targets must be attempted", deletions)
	}
}

// A genuinely failing deletion (access denied, not absence) still fails the
// strip — tolerance never extends to real errors.
func TestStripDeadMSIProductRealDeletionErrorsAreFatal(t *testing.T) {
	dir := t.TempDir()
	fake, ops := fakeStripOps()
	code := "{148878BD-A2A5-4CF1-A103-2BA632F41953}"
	fake.installed[code] = true
	fake.names[code] = "WCF Data Services Tools for Microsoft Visual Studio 2012"
	fake.publishers[code] = "Microsoft Corporation"
	fake.versions[code] = "5.0.50710.0"
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{
		SuiteID: "microsoft-visual-studio-2012", ProductCode: code,
		ProductName: "WCF", Kind: "step", ExitCode: 0x643, Timestamp: time.Now().Format(time.RFC3339),
	})
	ops.deleteKey = func(root, path string) error { return errors.New("Access is denied") }
	ops.notFound = func(err error) bool { return errors.Is(err, errStripNotFoundForTest) }
	if err := stripDeadMSIProductWithStore(t.Context(), code, "microsoft-visual-studio-2012", ops, dir); err == nil {
		t.Fatal("access-denied deletion must fail the strip")
	}
}

var errStripNotFoundForTest = errors.New("The system cannot find the file specified")

func TestStripDeadMSIRetryCompletesAllKeys(t *testing.T) {
	dir := t.TempDir()
	fake, ops := fakeStripOps()
	const code, suite = "{11111111-2222-3333-4444-555555555555}", "microsoft-visual-studio-2012"
	fake.installed[code], fake.names[code] = true, "Microsoft Visual Studio 2012 Shell"
	fake.publishers[code], fake.versions[code] = "Microsoft Corporation", "11.0.50727"
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{SuiteID: suite, ProductCode: code, Kind: "step", ExitCode: 1603})
	remove := ops.deleteKey
	ops.deleteKey = func(root, path string) error {
		if root == "HKLM32" {
			return errors.New("simulated failure")
		}
		return remove(root, path)
	}
	if err := stripDeadMSIProductWithStore(t.Context(), code, suite, ops, dir); err == nil {
		t.Fatal("first attempt should fail")
	}
	ops.deleteKey = remove
	if err := stripDeadMSIProductWithStore(t.Context(), code, suite, ops, dir); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleted) != 3 {
		t.Fatalf("reported success after removing %d of 3 keys", len(fake.deleted))
	}
}

func TestMSITransientExitAllowsRetry(t *testing.T) {
	for _, exit := range []uint32{1602, 1618} {
		dir := t.TempDir()
		t.Setenv("QC_TEST_CONFIG_DIR", dir)
		app := suiteTestApp("{CORE}")
		step := app.Suite.Products[0]
		step.Role, step.Order = SuiteProductSatellite, 0
		step.Product.ProductCode, step.Product.ProductName = "{SAT}", "satellite"
		app.Suite.Products = append([]SuiteProduct{step}, app.Suite.Products...)
		r, fake := suiteRuntime(suiteProducts("{SAT}", "{CORE}"))
		fake.failAt, fake.exit = "{SAT}", exit
		err := runSuiteRecoveryUninstaller(app, r)
		var failed *SuiteStepError
		if !errors.As(err, &failed) || failed.ExitCode != exit || !slices.Equal(fake.calls, []string{"{SAT}"}) {
			t.Errorf("exit %d: expected stop at satellite, calls=%v error=%v", exit, fake.calls, err)
		}
		if _, eligible := deadEvidenceFromError(app.Suite.ID, err); eligible {
			t.Errorf("exit %d authorized stripping", exit)
		}
		recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{SuiteID: app.Suite.ID, ProductCode: "{SAT}", Kind: "step", ExitCode: exit})
		if len(readDeadMSIEvidence(dir)) != 0 {
			t.Errorf("exit %d: legacy transient evidence still eligible", exit)
		}
	}
}

func TestStripDeadMSIRequiresConfirmedAbsenceWithoutProductFacts(t *testing.T) {
	const code, suite = "{11111111-2222-3333-4444-555555555555}", "microsoft-visual-studio-2012"
	dir := t.TempDir()
	recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{SuiteID: suite, ProductCode: code, Kind: "step", ExitCode: 1603})
	fake, ops := fakeStripOps()
	ops.keyAbsent = func(root, path string) bool { return root != "HKLM32" }
	err := stripDeadMSIProductWithStore(t.Context(), code, suite, ops, dir)
	var refused *SuiteStripGateError
	if !errors.As(err, &refused) || len(fake.deleted) != 0 {
		t.Fatalf("missing live identity with an unconfirmed ARP key: err=%v deleted=%v", err, fake.deleted)
	}
	ops.keyAbsent = func(string, string) bool { return true }
	if err := stripDeadMSIProductWithStore(t.Context(), code, suite, ops, dir); err != nil || len(fake.deleted) != 0 {
		t.Fatalf("already absent: err=%v deleted=%v", err, fake.deleted)
	}
}

func TestDeadMSIListingRequiresCurrentOwnership(t *testing.T) {
	const suite = "microsoft-visual-studio-2012"
	dir := t.TempDir()
	for _, code := range []string{"{AAAA1111-2222-3333-4444-555555555555}", "{aaaa1111-2222-3333-4444-555555555555}", "{BBBB1111-2222-3333-4444-555555555555}"} {
		recordDeadMSIProductForTest(dir, DeadMSIProductEvidence{SuiteID: suite, ProductCode: code, ProductName: "old label", Kind: "step", ExitCode: 1603})
	}
	rows := deadSuiteProducts(t.Context(), suite, dir, func(code string) (platform.MSIProduct, bool) {
		if strings.HasPrefix(code, "{B") {
			return vsProduct(code, "Visual Studio 2022", "17.0", true), true
		}
		return vsProduct(code, "Microsoft Visual Studio 2012 Shell", "11.0", true), true
	})
	if len(rows) != 1 || rows[0].ProductName != "Microsoft Visual Studio 2012 Shell" {
		t.Fatalf("dead registration list contains %d rows or stale names", len(rows))
	}
}
