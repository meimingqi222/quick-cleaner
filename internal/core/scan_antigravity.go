package core

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

const antigravityActiveCooldown = 24 * time.Hour

type antigravityRootSpec struct {
	dir string
	zh  string
	en  string
}

var antigravityRoots = []antigravityRootSpec{
	{dir: "antigravity", zh: "Antigravity", en: "Antigravity"},
	{dir: "antigravity-cli", zh: "Antigravity CLI", en: "Antigravity CLI"},
	{dir: "antigravity-acp", zh: "Antigravity ACP", en: "Antigravity ACP"},
	{dir: "antigravity-ide", zh: "Antigravity IDE", en: "Antigravity IDE"},
}

type antigravityBrainLeaf struct {
	rel string
	zh  string
	en  string
}

var antigravityBrainLeaves = []antigravityBrainLeaf{
	{rel: "scratch", zh: "会话临时缓存", en: "scratch"},
	{rel: ".tempmediaStorage", zh: "临时媒体缓存", en: "temp media"},
	{rel: "browser_sandbox/screenshots", zh: "浏览器截图缓存", en: "browser screenshots"},
}

func antigravityTempTargets(s *rules.RuleSnapshot, home string) []ScanTarget {
	return antigravityTempTargetsWith(s, home, time.Now(), antigravityActiveCooldown, platform.IsFileLocked)
}

func antigravityTempTargetsWith(s *rules.RuleSnapshot, home string, now time.Time, cooldown time.Duration, isLocked func(string) bool) []ScanTarget {
	if home == "" {
		return nil
	}
	gemini := filepath.Join(home, ".gemini")
	if info, err := os.Lstat(gemini); err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return nil
	}
	var targets []ScanTarget
	for _, spec := range antigravityRoots {
		root := filepath.Join(gemini, spec.dir)
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || cleaner.IsLink(info) {
			continue
		}
		targets = append(targets, antigravityBrainTargets(s, spec, root, now, cooldown, isLocked)...)
		targets = append(targets, antigravityRecordingTargets(s, spec, root, now, cooldown, isLocked)...)
	}
	return targets
}

func antigravityBrainTargets(s *rules.RuleSnapshot, spec antigravityRootSpec, root string, now time.Time, cooldown time.Duration, isLocked func(string) bool) []ScanTarget {
	brain := filepath.Join(root, "brain")
	info, err := os.Lstat(brain)
	if err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return nil
	}
	entries, err := os.ReadDir(brain)
	if err != nil {
		return nil
	}
	var targets []ScanTarget
	for _, entry := range entries {
		convID := entry.Name()
		if !antigravityConversationID(convID) {
			continue
		}
		convDir := filepath.Join(brain, convID)
		cInfo, err := os.Lstat(convDir)
		if err != nil || !cInfo.IsDir() || cleaner.IsLink(cInfo) {
			continue
		}
		// Fast conversation-level check before probing individual leaves.
		if antigravityConversationBaseActive(root, convID, now, cooldown, isLocked) {
			continue
		}
		short := antigravityShortID(convID)
		for _, leaf := range antigravityBrainLeaves {
			targetPath := filepath.Join(convDir, filepath.FromSlash(leaf.rel))
			lInfo, err := os.Lstat(targetPath)
			if err != nil || !lInfo.IsDir() || cleaner.IsLink(lInfo) {
				continue
			}
			if !dirHasEntries(targetPath) || antigravityTargetRecent(targetPath, now, cooldown) {
				continue
			}
			label := NewText(
				spec.zh+" · "+leaf.zh+" ("+short+")",
				spec.en+" · "+leaf.en+" ("+short+")",
			)
			targets = append(targets, ProviderTarget(s, "engine", "development_candidate", targetPath, label, AiAgents, Operation{Kind: OpContents}, true))
		}
	}
	return targets
}

func antigravityRecordingTargets(s *rules.RuleSnapshot, spec antigravityRootSpec, root string, now time.Time, cooldown time.Duration, isLocked func(string) bool) []ScanTarget {
	recordings := filepath.Join(root, "browser_recordings")
	info, err := os.Lstat(recordings)
	if err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return nil
	}
	entries, err := os.ReadDir(recordings)
	if err != nil {
		return nil
	}
	var targets []ScanTarget
	for _, entry := range entries {
		convID := entry.Name()
		if !antigravityConversationID(convID) {
			continue
		}
		targetPath := filepath.Join(recordings, convID)
		rInfo, err := os.Lstat(targetPath)
		if err != nil || !rInfo.IsDir() || cleaner.IsLink(rInfo) {
			continue
		}
		if !dirHasEntries(targetPath) {
			continue
		}
		if antigravityConversationActive(root, convID, targetPath, now, cooldown, isLocked) {
			continue
		}
		short := antigravityShortID(convID)
		label := NewText(
			spec.zh+" · 浏览器录屏缓存 ("+short+")",
			spec.en+" · browser recording ("+short+")",
		)
		targets = append(targets, ProviderTarget(s, "engine", "development_candidate", targetPath, label, AiAgents, Operation{Kind: OpTree}, true))
	}
	return targets
}

func antigravityConversationID(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || name == "temp" || name == "tmp" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func antigravityShortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func dirHasEntries(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return len(names) > 0 && (err == nil || err == io.EOF)
}

func pathIsRecent(path string, now time.Time, cooldown time.Duration) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	age := now.Sub(info.ModTime())
	return age < cooldown
}

func nonEmptyFileRecent(path string, now time.Time, cooldown time.Duration) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Size() == 0 {
		return false
	}
	return now.Sub(info.ModTime()) < cooldown
}

func antigravityConversationBaseActive(root, convID string, now time.Time, cooldown time.Duration, isLocked func(string) bool) bool {
	lockPath := filepath.Join(root, "presence", convID+".lock")
	if isLocked != nil && isLocked(lockPath) {
		return true
	}
	// SQLite WAL mode touches -shm and a 0-byte -wal even on read-only opens
	// (e.g. sidebar indexing); only a non-empty -wal indicates recent writes.
	if nonEmptyFileRecent(filepath.Join(root, "conversations", convID+".db-wal"), now, cooldown) {
		return true
	}
	indicators := []string{
		lockPath,
		filepath.Join(root, "conversations", convID+".db"),
		filepath.Join(root, "conversations", convID+".pb"),
		filepath.Join(root, "brain", convID),
		filepath.Join(root, "brain", convID, ".system_generated"),
		filepath.Join(root, "brain", convID, ".system_generated", "logs"),
		filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript_full.jsonl"),
	}
	for _, p := range indicators {
		if pathIsRecent(p, now, cooldown) {
			return true
		}
	}
	return false
}

// antigravityTargetRecent checks targetPath and up to two levels of children
// (bounded) so fresh writes inside nested directories such as scratch/DerivedData
// still keep the target protected even if the outer directory's mtime did not
// advance.
func antigravityTargetRecent(targetPath string, now time.Time, cooldown time.Duration) bool {
	if pathIsRecent(targetPath, now, cooldown) {
		return true
	}
	entries, err := os.ReadDir(targetPath)
	if err != nil {
		return !os.IsNotExist(err)
	}
	budget := 256
	for _, entry := range entries {
		if budget <= 0 {
			break
		}
		budget--
		child := filepath.Join(targetPath, entry.Name())
		if pathIsRecent(child, now, cooldown) {
			return true
		}
		if entry.IsDir() {
			nested, err := os.ReadDir(child)
			if err != nil {
				continue
			}
			for _, sub := range nested {
				if budget <= 0 {
					break
				}
				budget--
				if pathIsRecent(filepath.Join(child, sub.Name()), now, cooldown) {
					return true
				}
			}
		}
	}
	return false
}

func antigravityConversationActive(root, convID, targetPath string, now time.Time, cooldown time.Duration, isLocked func(string) bool) bool {
	return antigravityConversationBaseActive(root, convID, now, cooldown, isLocked) ||
		antigravityTargetRecent(targetPath, now, cooldown)
}

func isAntigravityRootName(name string) bool {
	return slices.ContainsFunc(antigravityRoots, func(spec antigravityRootSpec) bool {
		return strings.EqualFold(spec.dir, name)
	})
}

// parseAntigravityTempPath recognizes the four Antigravity conversation temp
// target layouts and returns the app-data root and conversation ID.
func parseAntigravityTempPath(path string) (root, convID string, ok bool) {
	cleaned := filepath.Clean(path)
	base := filepath.Base(cleaned)
	parent := filepath.Dir(cleaned)
	if parent == cleaned {
		return "", "", false
	}

	// <root>/browser_recordings/<convID>
	if strings.EqualFold(filepath.Base(parent), "browser_recordings") {
		candRoot := filepath.Dir(parent)
		if isAntigravityRootName(filepath.Base(candRoot)) && strings.EqualFold(filepath.Base(filepath.Dir(candRoot)), ".gemini") && antigravityConversationID(base) {
			return candRoot, base, true
		}
	}

	// <root>/brain/<convID>/(scratch|.tempmediaStorage)
	if strings.EqualFold(base, "scratch") || strings.EqualFold(base, ".tempmediaStorage") {
		candConv := filepath.Base(parent)
		candBrain := filepath.Dir(parent)
		candRoot := filepath.Dir(candBrain)
		if strings.EqualFold(filepath.Base(candBrain), "brain") && isAntigravityRootName(filepath.Base(candRoot)) && strings.EqualFold(filepath.Base(filepath.Dir(candRoot)), ".gemini") && antigravityConversationID(candConv) {
			return candRoot, candConv, true
		}
	}

	// <root>/brain/<convID>/browser_sandbox/screenshots
	if strings.EqualFold(base, "screenshots") && strings.EqualFold(filepath.Base(parent), "browser_sandbox") {
		convDir := filepath.Dir(parent)
		candConv := filepath.Base(convDir)
		candBrain := filepath.Dir(convDir)
		candRoot := filepath.Dir(candBrain)
		if strings.EqualFold(filepath.Base(candBrain), "brain") && isAntigravityRootName(filepath.Base(candRoot)) && strings.EqualFold(filepath.Base(filepath.Dir(candRoot)), ".gemini") && antigravityConversationID(candConv) {
			return candRoot, candConv, true
		}
	}

	return "", "", false
}

// IsActiveAntigravityTemp reports whether path is an Antigravity conversation
// temporary directory whose owning conversation is currently active or within
// the recency cooldown window.
func IsActiveAntigravityTemp(path string) bool {
	return isActiveAntigravityTempWith(path, time.Now(), antigravityActiveCooldown, platform.IsFileLocked)
}

func isActiveAntigravityTempWith(path string, now time.Time, cooldown time.Duration, isLocked func(string) bool) bool {
	root, convID, ok := parseAntigravityTempPath(path)
	if !ok {
		return false
	}
	return antigravityConversationActive(root, convID, path, now, cooldown, isLocked)
}
