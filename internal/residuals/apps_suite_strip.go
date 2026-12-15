package residuals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

var msiProductCode = regexp.MustCompile(`(?i)^\{[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\}$`)

// MSIPackedProductCode compresses a product code the way Windows Installer
// names registration keys: hex fields 1-3 reversed character-wise, fields 4-5
// nibble-swapped within each byte. Ground truth verified against the live
// UserData\S-1-5-18\Products keys on 2026-11-30.
func MSIPackedProductCode(code string) string {
	if !msiProductCode.MatchString(code) {
		return ""
	}
	hex := strings.ToUpper(strings.ReplaceAll(code[1:len(code)-1], "-", ""))
	var b strings.Builder
	reverse := func(s string) {
		for i := len(s) - 1; i >= 0; i-- {
			b.WriteByte(s[i])
		}
	}
	reverse(hex[0:8])
	reverse(hex[8:12])
	reverse(hex[12:16])
	for i := 16; i < 32; i += 2 {
		b.WriteByte(hex[i+1])
		b.WriteByte(hex[i])
	}
	return b.String()
}

// DeadMSIProductEvidence is the typed proof that the verified MSI uninstall
// path already failed for this exact product. It is the only key that opens
// the registration-strip path: without it stripping would be the silent
// file-delete fallback the suite design forbids.
type DeadMSIProductEvidence struct {
	SuiteID     string `json:"suite"`
	ProductCode string `json:"code"`
	ProductName string `json:"name"`
	Kind        string `json:"kind"`
	ExitCode    uint32 `json:"exit,omitempty"`
	Timestamp   string `json:"ts"`
}

type SuiteStripGateError struct{ ProductCode, Reason string }

func (e *SuiteStripGateError) Error() string {
	return fmt.Sprintf("registration strip refused for %s: %s", e.ProductCode, e.Reason)
}

type SuiteStripVerifyError struct{ ProductCode string }

func (e *SuiteStripVerifyError) Error() string {
	return fmt.Sprintf("registration strip did not remove %s from Windows Installer", e.ProductCode)
}

func deadMSIEvidencePath(dir string) string { return filepath.Join(dir, "dead-products.jsonl") }

// RecordDeadMSIProduct extracts typed suite-uninstall failures into the
// evidence store. Untyped errors never qualify: the strip gate must know
// exactly which product died and how.
func RecordDeadMSIProduct(suiteID string, err error) {
	evidence, ok := deadEvidenceFromError(suiteID, err)
	if !ok {
		return
	}
	dir, available := core.ConfigDir()
	if !available || os.MkdirAll(dir, 0777) != nil {
		return
	}
	line, marshalErr := json.Marshal(evidence)
	if marshalErr != nil {
		return
	}
	path := deadMSIEvidencePath(dir)
	content, _ := os.ReadFile(path)
	content = append(content, line...)
	content = append(content, '\n')
	_ = core.WritePrivateFile(path, content)
}

func deadEvidenceFromError(suiteID string, err error) (DeadMSIProductEvidence, bool) {
	evidence := DeadMSIProductEvidence{SuiteID: suiteID, Timestamp: time.Now().Format(time.RFC3339)}
	var step *SuiteStepError
	if errors.As(err, &step) {
		evidence.ProductCode, evidence.ProductName, evidence.Kind, evidence.ExitCode = step.ProductCode, step.ProductName, "step", step.ExitCode
		return evidence, !msiRetryableExit(step.ExitCode)
	}
	var incomplete *SuiteStepIncompleteError
	if errors.As(err, &incomplete) {
		evidence.ProductCode, evidence.ProductName, evidence.Kind = incomplete.ProductCode, incomplete.ProductName, "incomplete"
		return evidence, true
	}
	return evidence, false
}

func readDeadMSIEvidence(dir string) []DeadMSIProductEvidence {
	content, err := os.ReadFile(deadMSIEvidencePath(dir))
	if err != nil {
		return nil
	}
	var out []DeadMSIProductEvidence
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var evidence DeadMSIProductEvidence
		if json.Unmarshal([]byte(line), &evidence) != nil || evidence.ProductCode == "" {
			continue
		}
		switch evidence.Kind {
		case "step":
			if msiRetryableExit(evidence.ExitCode) {
				continue
			}
		case "incomplete":
		default:
			continue
		}
		out = append(out, evidence)
	}
	return out
}

// DeadSuiteProducts is the evidence filtered to products that still need the
// strip: still registered with Windows Installer and still claimed by the
// suite profile. Dead rows the machine already forgot drop out naturally.
func DeadSuiteProducts(ctx context.Context, suiteID string) []DeadMSIProductEvidence {
	dir, available := core.ConfigDir()
	if !available {
		return nil
	}
	return deadSuiteProducts(ctx, suiteID, dir, platform.ReadMSIProduct)
}

func deadSuiteProducts(ctx context.Context, suiteID, dir string, lookup func(string) (platform.MSIProduct, bool)) []DeadMSIProductEvidence {
	var profile *SuiteProfile
	for _, p := range builtInSuiteProfiles() {
		if p.ID == suiteID {
			profile = &p
			break
		}
	}
	if profile == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []DeadMSIProductEvidence
	for _, evidence := range readDeadMSIEvidence(dir) {
		if ctx.Err() != nil {
			return nil
		}
		code := strings.ToUpper(evidence.ProductCode)
		if evidence.SuiteID != suiteID || seen[code] || !msiProductCode.MatchString(code) {
			continue
		}
		seen[code] = true
		product, installed := lookup(code)
		if !installed || !suiteProfileClaims(*profile, product) {
			continue
		}
		evidence.ProductName = product.ProductName
		out = append(out, evidence)
	}
	return out
}

type suiteStripOps struct {
	deleteKey   func(root, path string) error
	keyAbsent   func(root, path string) bool
	notFound    func(err error) bool
	installed   func(code string) bool
	productFact func(code string) (name, publisher, version string, ok bool)
}

// StripDeadMSIProduct removes a proven-dead product's Windows Installer
// registration so the suite can finish its lifecycle. It never touches files:
// orphaned payloads become ordinary residuals owned by the existing scan.
func StripDeadMSIProduct(ctx context.Context, productCode, suiteID string) error {
	if runtime.GOOS != "windows" {
		return errors.New("MSI registration strip is unsupported on this platform")
	}
	dir, available := core.ConfigDir()
	if !available {
		return &SuiteStripGateError{ProductCode: productCode, Reason: "evidence store unavailable"}
	}
	return stripDeadMSIProductWithStore(ctx, productCode, suiteID, nativeSuiteStripOps(ctx), dir)
}

// stripDeadMSIProductWithStore enforces the three gates in order — typed death
// evidence, live profile claim, still registered — then removes exactly the
// product's own registration and verifies enumeration forgets it. Component
// reverse-references are never touched: they are shared with other products
// and stripping them can break installations that still work.
func stripDeadMSIProductWithStore(ctx context.Context, productCode, suiteID string, ops suiteStripOps, storeDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	evidence := false
	for _, entry := range readDeadMSIEvidence(storeDir) {
		if entry.SuiteID == suiteID && strings.EqualFold(entry.ProductCode, productCode) {
			evidence = true
		}
	}
	if !evidence {
		return &SuiteStripGateError{ProductCode: productCode, Reason: "no typed death evidence recorded"}
	}
	packed := MSIPackedProductCode(productCode)
	if packed == "" {
		return &SuiteStripGateError{ProductCode: productCode, Reason: "unparseable product code"}
	}
	targets := [][2]string{
		{"HKLM32", `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\` + productCode},
		{"HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\` + productCode},
		{"HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData\S-1-5-18\Products\` + packed},
	}
	name, publisher, version, ok := ops.productFact(productCode)
	if !ok {
		// Older attempts may have removed Installer identity before the ARP keys.
		for _, target := range targets {
			if !ops.keyAbsent(target[0], target[1]) {
				return &SuiteStripGateError{ProductCode: productCode, Reason: "remaining registration cannot be verified against live product facts"}
			}
		}
		if ops.installed(productCode) {
			return &SuiteStripVerifyError{ProductCode: productCode}
		}
		return nil
	}
	claimed := false
	for _, profile := range builtInSuiteProfiles() {
		if profile.ID != suiteID {
			continue
		}
		claimed = suiteProfileClaims(profile, platform.MSIProduct{ProductName: name, Publisher: publisher, Version: version, ProductCode: productCode})
	}
	if !claimed {
		return &SuiteStripGateError{ProductCode: productCode, Reason: "product no longer claimed by the suite profile"}
	}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := ops.deleteKey(target[0], target[1])
		if err != nil && (ops.notFound == nil || !ops.notFound(err)) {
			return err
		}
		// Keep the Installer identity available for retry until both ARP views are clear.
		if !ops.keyAbsent(target[0], target[1]) {
			return &SuiteStripVerifyError{ProductCode: productCode}
		}
	}
	if ops.installed(productCode) {
		return &SuiteStripVerifyError{ProductCode: productCode}
	}
	return nil
}

func recordDeadMSIProductForTest(dir string, evidence DeadMSIProductEvidence) {
	line, _ := json.Marshal(evidence)
	path := deadMSIEvidencePath(dir)
	content, _ := os.ReadFile(path)
	content = append(content, line...)
	content = append(content, '\n')
	_ = os.WriteFile(path, content, 0600)
}
