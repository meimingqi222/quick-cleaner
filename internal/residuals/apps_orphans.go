package residuals

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/platform"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

func isUUIDLike(value string) bool {
	parts := strings.Split(value, "-")
	lengths := []int{8, 4, 4, 4, 12}
	if len(parts) != len(lengths) {
		return false
	}
	for i, part := range parts {
		if len(part) != lengths[i] {
			return false
		}
		for _, c := range []byte(part) {
			if !(c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

func orphanBundleID(name string, suffixes []string) (string, bool) {
	if strings.HasPrefix(name, ".") {
		return "", false
	}
	stem := name
	for _, suffix := range suffixes {
		if strings.HasSuffix(asciiLower(name), suffix) {
			stem = name[:len(name)-len(suffix)]
			break
		}
	}
	if at := strings.LastIndexByte(stem, '.'); at >= 0 && isUUIDLike(stem[at+1:]) {
		stem = stem[:at]
	}
	if !platform.ValidBundleID(stem) {
		return "", false
	}
	parts := strings.Split(stem, ".")
	tld := parts[0]
	if len(tld) < 2 || len(tld) > 8 {
		return "", false
	}
	for _, c := range []byte(tld) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return "", false
		}
	}
	if len(parts) == 2 {
		if !strings.ContainsAny(parts[1], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			return "", false
		}
	} else if len(tld) != 2 && !slices.Contains([]string{"com", "org", "net", "edu", "gov", "app", "dev", "info", "biz", "xyz", "pro", "cloud", "tech", "software", "tools", "games", "studio", "design", "online", "site", "name", "local", "group"}, asciiLower(tld)) {
		return "", false
	}
	return asciiLower(stem), true
}

func appleOwnedBundleID(id string) bool {
	return strings.HasPrefix(id, "com.apple.") || strings.Contains(id, ".apple.") || strings.HasSuffix(id, ".apple")
}

// toolNamespaceID reports whether id belongs to a declared runtime/CLI
// namespace: a reverse-DNS name whose owner is a live tool, never an app
// bundle. The declaration is a rule list on purpose — the same name can show up
// under any orphan root, and a shared vendor prefix is not the same claim:
// com.google and com.jetbrains also own real products.
func toolNamespaceID(id string, definition *rules.RuleDefinition) bool {
	if definition == nil {
		return false
	}
	id = asciiLower(id)
	for _, prefix := range definition.Lists["tool_namespace_prefixes"] {
		prefix = asciiLower(strings.TrimSpace(prefix))
		if prefix != "" && (id == prefix || strings.HasPrefix(id, prefix+".")) {
			return true
		}
	}
	return false
}

func orphanID(id string, installed map[string]struct{}) bool {
	if _, ok := installed[id]; ok {
		return false
	}
	parts := strings.Split(id, ".")
	for depth := 2; depth < len(parts); depth++ {
		prefix := strings.Join(parts[:depth], ".")
		if _, ok := installed[prefix]; ok {
			return false
		}
		for known := range installed {
			if strings.HasPrefix(known, prefix+".") {
				return false
			}
		}
	}
	for known := range installed {
		if strings.HasPrefix(known, id+".") {
			return false
		}
	}
	return true
}

func lowerBundleIDs(ids map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for id := range ids {
		out[asciiLower(id)] = struct{}{}
	}
	return out
}

func allocatedResidualSize(ctx context.Context, root string) uint64 {
	if size, ok := core.IndexedDirectorySize(ctx, root); ok {
		return size
	}
	var size uint64
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				size += platform.AllocatedFileSize(info)
			}
		}
		return nil
	})
	return size
}

// orphanSharedKey 把规则里相对 ~/Library 的路径归一成小写斜杠形式，用于与目录条目做大小写无关匹配。
func orphanSharedKey(path string) string {
	return asciiLower(strings.ReplaceAll(path, `\`, "/"))
}

// macStringSlice decodes launchd plist keys (such as AssociatedBundleIdentifiers)
// that Apple's schema allows as either a single string or an array of strings.
type macStringSlice []string

func (s *macStringSlice) UnmarshalJSON(data []byte) error {
	var single string
	if json.Unmarshal(data, &single) == nil {
		*s = macStringSlice{single}
		return nil
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*s = macStringSlice(list)
	return nil
}

type macLaunchAgentPlist struct {
	Label                       string         `json:"Label"`
	Program                     string         `json:"Program"`
	ProgramArguments            []string       `json:"ProgramArguments"`
	BundleProgram               string         `json:"BundleProgram"`
	AssociatedBundleIdentifiers macStringSlice `json:"AssociatedBundleIdentifiers"`
}

func macVolumeRoot(path string) (string, bool) {
	cleaned := filepath.ToSlash(filepath.Clean(path))
	rest, ok := strings.CutPrefix(cleaned, "/Volumes/")
	if !ok || rest == "" {
		return "", false
	}
	vol, _, _ := strings.Cut(rest, "/")
	if vol == "" || vol == "." || vol == ".." {
		return "", false
	}
	return "/Volumes/" + vol, true
}

func macPathInTrash(path, trash string) bool {
	if trash == "" {
		return false
	}
	resolvedTrash := trash
	if resolved, err := filepath.EvalSymlinks(trash); err == nil {
		resolvedTrash = resolved
	}
	resolvedPath := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		resolvedPath = resolved
	}
	return cleaner.AtOrUnder(cleaner.Norm(resolvedPath), cleaner.Norm(resolvedTrash))
}

// orphanLaunchAgentOwner verifies a user LaunchAgent plist before admitting it
// as an orphan candidate. CLI daemons and Homebrew services live in
// ~/Library/LaunchAgents without owning an .app bundle; filename matching alone
// treats their live plists as uninstalled apps. Fail closed on unreadable,
// unparseable, relative-command, or unmounted-volume plists.
func orphanLaunchAgentOwner(root, name, trash string, installed map[string]struct{}, definition *rules.RuleDefinition, read func(string) ([]byte, error)) (string, bool) {
	if definition == nil || read == nil || !strings.EqualFold(filepath.Ext(name), ".plist") {
		return "", false
	}
	path := filepath.Join(root, name)
	confined, err := rules.ConfinedRuleFile(root, path)
	if err != nil || !confined {
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	data, err := read(path)
	if err != nil {
		return "", false
	}
	var plist macLaunchAgentPlist
	if json.Unmarshal(data, &plist) != nil {
		return "", false
	}
	ownerAlive := func(id string) bool {
		id = asciiLower(strings.TrimSpace(id))
		return appleOwnedBundleID(id) || toolNamespaceID(id, definition) || !orphanID(id, installed)
	}
	var validAssoc []string
	for _, raw := range plist.AssociatedBundleIdentifiers {
		assoc := strings.TrimSpace(raw)
		if !platform.ValidBundleID(assoc) {
			continue
		}
		if ownerAlive(assoc) {
			return "", false
		}
		validAssoc = append(validAssoc, assoc)
	}
	label := strings.TrimSpace(plist.Label)
	if platform.ValidBundleID(label) && ownerAlive(label) {
		return "", false
	}
	fileID, hasFileID := orphanBundleID(name, definition.Lists["id_file_suffixes"])
	if hasFileID && ownerAlive(fileID) {
		return "", false
	}
	program := strings.TrimSpace(plist.Program)
	if program == "" && len(plist.ProgramArguments) > 0 {
		program = strings.TrimSpace(plist.ProgramArguments[0])
	}
	if program != "" {
		if !filepath.IsAbs(program) {
			return "", false
		}
		if vol, ok := macVolumeRoot(program); ok {
			if _, err := os.Stat(vol); err != nil {
				return "", false
			}
		}
		if _, err := os.Stat(program); err == nil {
			if !macPathInTrash(program, trash) {
				return "", false
			}
		} else if !os.IsNotExist(err) {
			return "", false
		}
	} else if strings.TrimSpace(plist.BundleProgram) == "" || len(validAssoc) == 0 {
		return "", false
	}
	var owner string
	switch {
	case len(validAssoc) == 1:
		owner = asciiLower(validAssoc[0])
	case hasFileID:
		owner = fileID
	case platform.ValidBundleID(label):
		owner = asciiLower(label)
	default:
		return "", false
	}
	if ownerAlive(owner) {
		return "", false
	}
	return owner, true
}

func scanOrphanResidualsIn(ctx context.Context, home string, installed map[string]struct{}, snapshot *rules.RuleSnapshot) (ResidualScanResult, error) {
	return scanOrphanResidualsWith(ctx, home, installed, snapshot, core.ReadPlistJSON)
}

func scanOrphanResidualsWith(ctx context.Context, home string, installed map[string]struct{}, snapshot *rules.RuleSnapshot, readPlist func(string) ([]byte, error)) (ResidualScanResult, error) {
	result := ResidualScanResult{Scope: ResidualScopeOrphanLeftovers}
	definition := snapshot.Definition("residual-macos")
	if definition == nil {
		return result, nil
	}
	rule := core.NewRuleRef(snapshot, "residual-macos", "")
	suffixes := definition.Lists["id_file_suffixes"]
	trash := filepath.Join(home, ".Trash")
	// review_dirs 声明的共享父目录（SDK/CrashReporter 容器）不归任何应用：父目录
	// 本身绝不是孤儿目标，只按子项的 Bundle ID 归因（P31）。
	shared := map[string]ResidualSource{}
	for _, row := range definition.Locations["review_dirs"] {
		shared[orphanSharedKey(row.Path)] = row.Source
	}
	excluded := map[string]bool{}
	for _, row := range definition.Locations["orphan_excluded_dirs"] {
		excluded[orphanSharedKey(row.Path)] = true
	}
	addItem := func(path, id string, source ResidualSource) {
		kind := ResidualKind{Type: ResidualFile, Path: path}
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			kind.Type = ResidualDirectory
		}
		item := PossibleResidual(kind, source).WithEvidence(EvidenceOrphanHeuristic).ForBundle(id)
		item.Rule = &rule
		item.RequiresConfirmation = true
		result.Items = append(result.Items, item)
	}
	add := func(dir, name string, source ResidualSource) {
		if source == ResidualLaunchAgent {
			if id, ok := orphanLaunchAgentOwner(dir, name, trash, installed, definition, readPlist); ok {
				addItem(filepath.Join(dir, name), id, source)
			}
			return
		}
		id, ok := orphanBundleID(name, suffixes)
		if !ok || appleOwnedBundleID(id) || toolNamespaceID(id, definition) || !orphanID(id, installed) {
			return
		}
		addItem(filepath.Join(dir, name), id, source)
	}
	for _, location := range definition.Locations["orphan_roots"] {
		root := filepath.Join(home, "Library", filepath.FromSlash(location.Path))
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ResidualScanResult{}, ctx.Err()
			}
			key := orphanSharedKey(location.Path + "/" + entry.Name())
			if excluded[key] {
				continue
			}
			path := filepath.Join(root, entry.Name())
			if source, isShared := shared[key]; isShared {
				// Lstat 不跟随符号链接：链接到目录的条目不展开子项。
				info, err := os.Lstat(path)
				if err != nil || !info.IsDir() {
					continue
				}
				children, err := os.ReadDir(path)
				if err != nil {
					continue
				}
				for _, child := range children {
					if ctx.Err() != nil {
						return ResidualScanResult{}, ctx.Err()
					}
					add(path, child.Name(), source)
				}
				continue
			}
			add(root, entry.Name(), location.Source)
		}
	}
	// Size candidates in parallel: a serial walk per candidate multiplies the
	// sweep by every large directory a vendor leaves behind.
	core.BoundedEach(ctx, len(result.Items), min(8, max(1, runtime.GOMAXPROCS(0))), func(i int) {
		result.Items[i].Kind.Bytes = allocatedResidualSize(ctx, result.Items[i].Kind.Path)
	})
	slices.SortStableFunc(result.Items, func(a, b ResidualItem) int {
		if a.Size() > b.Size() {
			return -1
		}
		if a.Size() < b.Size() {
			return 1
		}
		return 0
	})
	for _, item := range result.Items {
		result.TotalFileSize += item.Size()
	}
	return result, ctx.Err()
}

func classifyOrphanEvidence(result *ResidualScanResult, installed, removed map[string]struct{}) {
	result.Items = slices.DeleteFunc(result.Items, func(item ResidualItem) bool { id, ok := item.Owner(); return !ok || !orphanID(id, installed) })
	result.TotalFileSize = 0
	for i := range result.Items {
		item := &result.Items[i]
		id, _ := item.Owner()
		if _, ok := removed[id]; ok {
			item.Confidence = Certain
		}
		item.RequiresConfirmation = true
		result.TotalFileSize += item.Size()
	}
}

func orphanOwnersGone(items []ResidualItem, installed map[string]struct{}) bool {
	if len(items) == 0 {
		return false
	}
	for _, item := range items {
		id, ok := item.Owner()
		if !ok || !orphanID(id, installed) {
			return false
		}
	}
	return true
}

func orphanOwnersGoneWith(items []ResidualItem, home string, installed map[string]struct{}, definition *rules.RuleDefinition, readPlist func(string) ([]byte, error)) bool {
	if !orphanOwnersGone(items, installed) {
		return false
	}
	trash := filepath.Join(home, ".Trash")
	for _, item := range items {
		if item.Source == ResidualLaunchAgent && item.Kind.Type == ResidualFile {
			if _, ok := orphanLaunchAgentOwner(filepath.Dir(item.Kind.Path), filepath.Base(item.Kind.Path), trash, installed, definition, readPlist); !ok {
				return false
			}
		}
	}
	return true
}
