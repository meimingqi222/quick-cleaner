package app

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

// orphanRowID is the tray/review identity of the background orphan batch. It
// is deliberately distinct from observed uninstall IDs: an orphan batch is a
// candidate list, not proof that a particular app was removed.
const orphanRowID = "orphans"

// orphanBatchFingerprint identifies one owner+path set. Byte counts and order
// are excluded: a rescan that only writes more data into the same directories
// must keep the user's selection and suppression state.
func orphanBatchFingerprint(items []residuals.ResidualItem) string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		id, ok := item.Owner()
		if !ok || id == "" {
			id = filepath.Base(item.Kind.Path)
		}
		keys = append(keys, strings.ToLower(id)+"\x00"+strings.ToLower(filepath.ToSlash(item.Kind.Path)))
	}
	slices.Sort(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\x01")))
	return hex.EncodeToString(sum[:])[:16]
}

// splitOrphanCandidates folds zero-byte entries out of the actionable list.
// Empty directories reclaim nothing and are not worth an interrupt; the count
// is kept so the review can still state how many were folded.
func splitOrphanCandidates(items []residuals.ResidualItem) (actionable []residuals.ResidualItem, empty int) {
	actionable = make([]residuals.ResidualItem, 0, len(items))
	for _, item := range items {
		if item.Size() == 0 {
			empty++
			continue
		}
		actionable = append(actionable, item)
	}
	return actionable, empty
}

type suppressedOrphanEntry struct {
	Fingerprint  string
	Label        string
	SnoozedUntil int64
	Ignored      bool
}

func (r *Root) orphanBatchBlocked(fp string, now time.Time) bool {
	entry, ok := r.settings.OrphanSuppressed[fp]
	if !ok {
		return false
	}
	if entry.Ignored {
		return true
	}
	return entry.SnoozedUntil > now.Unix()
}

func (r *Root) rememberOrphanBatch(fp, label string, until time.Time, ignored bool) {
	if r.settings.OrphanSuppressed == nil {
		r.settings.OrphanSuppressed = map[string]core.OrphanSuppression{}
	}
	entry := core.OrphanSuppression{Label: label, SnoozedUntil: until.Unix(), Ignored: ignored}
	if ignored {
		entry.SnoozedUntil = 0
	}
	r.settings.OrphanSuppressed[fp] = entry
	r.save(r.settings)
	r.changed()
}

func (r *Root) setOrphanSnooze(fp, label string, until time.Time) {
	r.rememberOrphanBatch(fp, label, until, false)
}

func (r *Root) setOrphanIgnore(fp, label string) {
	r.rememberOrphanBatch(fp, label, time.Time{}, true)
}

func (r *Root) restoreOrphanBatch(fp string) bool {
	if _, ok := r.settings.OrphanSuppressed[fp]; !ok {
		return false
	}
	delete(r.settings.OrphanSuppressed, fp)
	r.save(r.settings)
	r.changed()
	return true
}

func (r *Root) suppressedOrphanBatches() []suppressedOrphanEntry {
	out := make([]suppressedOrphanEntry, 0, len(r.settings.OrphanSuppressed))
	now := time.Now().Unix()
	for fp, entry := range r.settings.OrphanSuppressed {
		if !entry.Ignored && entry.SnoozedUntil <= now {
			continue
		}
		out = append(out, suppressedOrphanEntry{Fingerprint: fp, Label: entry.Label, SnoozedUntil: entry.SnoozedUntil, Ignored: entry.Ignored})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// snoozeLeftover and ignoreLeftover act on a tray row. Only orphan batches have
// a stable owner+path fingerprint; observed uninstalls keep their existing
// one-shot behaviour and are left alone.
func (r *Root) snoozeLeftover(id string, hours int) {
	l := r.findLeftover(id)
	if l == nil || l.result.Scope != residuals.ResidualScopeOrphanLeftovers || l.fingerprint == "" {
		return
	}
	r.setOrphanSnooze(l.fingerprint, l.app.Name, time.Now().Add(time.Duration(hours)*time.Hour))
	r.dropLeftoverRow(id)
	r.refreshTrayLeftovers()
}

func (r *Root) ignoreLeftover(id string) {
	l := r.findLeftover(id)
	if l == nil || l.result.Scope != residuals.ResidualScopeOrphanLeftovers || l.fingerprint == "" {
		return
	}
	r.setOrphanIgnore(l.fingerprint, l.app.Name)
	r.dropLeftoverRow(id)
	r.refreshTrayLeftovers()
}

func (r *Root) findLeftover(id string) *trayLeftover {
	for i := range r.trashLeftovers {
		if r.trashLeftovers[i].id == id {
			return &r.trashLeftovers[i]
		}
	}
	return nil
}
