package residuals

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

type macLaunchServiceRoots struct {
	daemons string
	helpers string
}

type macLaunchServicePlist struct {
	Label                       string   `json:"Label"`
	Program                     string   `json:"Program"`
	ProgramArguments            []string `json:"ProgramArguments"`
	AssociatedBundleIdentifiers []string `json:"AssociatedBundleIdentifiers"`
}

// parseMacLaunchService accepts only a daemon whose label, executable and
// AssociatedBundleIdentifiers all point at one app component. A label or helper
// name that merely shares a vendor prefix is not enough to delete a system job.
func parseMacLaunchService(plistPath string, data []byte, helpers string) (label, owner, helper string, ok bool) {
	var value macLaunchServicePlist
	if json.Unmarshal(data, &value) != nil || !platform.ValidBundleID(value.Label) {
		return "", "", "", false
	}
	if !strings.EqualFold(filepath.Base(plistPath), value.Label+".plist") || len(value.AssociatedBundleIdentifiers) != 1 {
		return "", "", "", false
	}
	owner = strings.TrimSpace(value.AssociatedBundleIdentifiers[0])
	if !platform.ValidBundleID(owner) || !residualLabelOwnedBy(value.Label, owner) {
		return "", "", "", false
	}
	program := strings.TrimSpace(value.Program)
	if program == "" && len(value.ProgramArguments) > 0 {
		program = strings.TrimSpace(value.ProgramArguments[0])
	}
	if !filepath.IsAbs(program) || !diskindex.PathWithin(program, helpers) {
		return "", "", "", false
	}
	confined, err := rules.ConfinedRuleFile(helpers, program)
	if err != nil || !confined {
		return "", "", "", false
	}
	rel, err := filepath.Rel(helpers, program)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || !strings.HasSuffix(parts[0], ".bundle") {
		return "", "", "", false
	}
	component := strings.TrimSuffix(parts[0], ".bundle")
	if !residualLabelOwnedBy(component, owner) {
		return "", "", "", false
	}
	helper = filepath.Join(helpers, parts[0])
	info, err := os.Lstat(helper)
	if err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return "", "", "", false
	}
	return value.Label, owner, helper, true
}

// scanMacLaunchServicesIn finds system daemons whose explicit associated app
// identity is no longer installed. It never guesses from a daemon name alone.
func scanMacLaunchServicesIn(ctx context.Context, roots macLaunchServiceRoots, installed map[string]struct{}, snapshot *rules.RuleSnapshot, read func(string) ([]byte, error)) ([]ResidualItem, error) {
	return scanMacLaunchServicesMatching(ctx, roots, snapshot, read, func(owner string) bool {
		return !appleOwnedBundleID(owner) &&
			!toolNamespaceID(owner, snapshot.Definition("residual-macos")) &&
			orphanID(strings.ToLower(owner), installed)
	})
}

// scanMacLaunchServicesForOwners finds daemons explicitly associated with one
// of the reviewed app's bundle identities, including before that app is removed.
func scanMacLaunchServicesForOwners(ctx context.Context, roots macLaunchServiceRoots, owners []string, snapshot *rules.RuleSnapshot, read func(string) ([]byte, error)) ([]ResidualItem, error) {
	known := make(map[string]struct{}, len(owners))
	for _, owner := range owners {
		known[strings.ToLower(owner)] = struct{}{}
	}
	return scanMacLaunchServicesMatching(ctx, roots, snapshot, read, func(owner string) bool {
		_, ok := known[strings.ToLower(owner)]
		return ok && !appleOwnedBundleID(owner)
	})
}

func scanMacLaunchServicesMatching(ctx context.Context, roots macLaunchServiceRoots, snapshot *rules.RuleSnapshot, read func(string) ([]byte, error), accept func(string) bool) ([]ResidualItem, error) {
	definition := snapshot.Definition("residual-macos")
	if definition == nil || roots.daemons == "" || roots.helpers == "" || read == nil || accept == nil {
		return nil, ctx.Err()
	}
	entries, err := os.ReadDir(roots.daemons)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ctx.Err()
		}
		return nil, err
	}
	rule := core.NewRuleRef(snapshot, "residual-macos", "")
	var items []ResidualItem
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".plist") {
			continue
		}
		plist := filepath.Join(roots.daemons, entry.Name())
		confined, err := rules.ConfinedRuleFile(roots.daemons, plist)
		if err != nil || !confined {
			continue
		}
		data, err := read(plist)
		if err != nil {
			continue
		}
		label, owner, helper, ok := parseMacLaunchService(plist, data, roots.helpers)
		if !ok || !accept(owner) {
			continue
		}
		kind := ResidualKind{
			Type: ResidualLaunchService, Path: plist, Bytes: allocatedResidualSize(ctx, helper),
			BundleID: owner, ServiceLabel: label, ServiceHelper: helper,
		}
		item := CertainResidual(kind, ResidualLaunchDaemon).WithEvidence(EvidenceAssociatedService).ForBundle(owner)
		item.Rule = &rule
		item.RequiresConfirmation = true
		if identity, ok := cleaner.CaptureIdentity(plist); ok {
			item.Identity = &identity
		}
		if identity, ok := cleaner.CaptureIdentity(helper); ok {
			item.HelperIdentity = &identity
		}
		items = append(items, item)
	}
	return items, ctx.Err()
}

// launchServiceCurrent re-reads the reviewed daemon immediately before cleanup.
// A replaced plist, label, owner or helper path revokes the whole service action.
func launchServiceCurrent(item ResidualItem, helpers string, read func(string) ([]byte, error)) bool {
	if item.Kind.Type != ResidualLaunchService || item.Identity == nil || !item.Identity.Recheck(item.Kind.Path) ||
		item.HelperIdentity == nil || !item.HelperIdentity.Recheck(item.Kind.ServiceHelper) {
		return false
	}
	if read == nil {
		return false
	}
	data, err := read(item.Kind.Path)
	if err != nil {
		return false
	}
	label, owner, helper, ok := parseMacLaunchService(item.Kind.Path, data, helpers)
	return ok && label == item.Kind.ServiceLabel && strings.EqualFold(owner, item.Kind.BundleID) && helper == item.Kind.ServiceHelper
}
