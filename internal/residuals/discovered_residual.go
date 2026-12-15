package residuals

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

// validateDiscoveredResidualClean grants authority only for the supplied reviewed
// items. It does not assert global application absence or replace deletion-time
// identity checks. Live inspection may shrink ownership, never expand the review.
func validateDiscoveredResidualClean(ctx context.Context, app InstalledApp, items []ResidualItem, inspect func(string, *rules.RuleSnapshot) *InstalledApp, processes func() ([]platform.AppRunningProcess, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d := app.Discovery
	if d == nil || d.Rule == nil || d.Rule.Snapshot() == nil || d.Rule.Origin() == nil {
		return errors.New("missing discovered source installation authority")
	}
	ref := *d.Rule
	if err := ref.Revalidate(); err != nil {
		return err
	}
	definition := ref.Snapshot().Definition(ref.ID())
	if definition == nil || definition.App == nil {
		return errors.New("missing source layout rule")
	}
	rule := *definition.App
	// The home is captured by the exact source-layout rule, not inferred from an
	// arbitrary executable's parent. Unknown portable evidence grants no home.
	home := ref.Scope()
	code := filepath.Join(home, filepath.FromSlash(rule.Source))
	if home == "" || !filepath.IsAbs(home) || !strings.HasPrefix(app.ID, "discovered:") || cleaner.Norm(strings.TrimPrefix(app.ID, "discovered:")) != cleaner.Norm(code) {
		return errors.New("discovered identity does not match source layout")
	}
	for _, item := range items {
		if item.Rule == nil || item.Rule.Origin() != ref.Origin() || item.Rule.ID() != ref.ID() || cleaner.Norm(item.Rule.Scope()) != cleaner.Norm(home) {
			return errors.New("residuals belong to different rule snapshots or installations")
		}
		if err := item.Rule.Revalidate(); err != nil {
			return err
		}
	}
	live := inspect(d.Executable, ref.Snapshot())
	if live == nil || live.ID != app.ID || live.Discovery == nil || live.Discovery.Rule == nil || live.Discovery.Rule.ID() != ref.ID() || live.Discovery.Rule.Origin() != ref.Snapshot() {
		return errors.New("source installation ownership changed since residual scan")
	}
	for _, item := range items {
		if item.Source != ResidualInstallDir {
			continue
		}
		path := item.Kind.Path
		exact := func(paths []string) bool {
			return slices.ContainsFunc(paths, func(p string) bool { return cleaner.Norm(p) == cleaner.Norm(path) })
		}
		if (item.Kind.Type != ResidualFile && item.Kind.Type != ResidualDirectory) || !exact(d.ProgramPaths) || !exact(live.Discovery.ProgramPaths) {
			return errors.New("program ownership changed since residual scan")
		}
	}
	owners, err := processes()
	if err := sourceInstallIdle(home, rule, owners, err); err != nil {
		return err
	}
	return ctx.Err()
}
