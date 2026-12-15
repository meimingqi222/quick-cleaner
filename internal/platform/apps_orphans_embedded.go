package platform

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	macEmbeddedChunkBytes   = 256 * 1024
	macEmbeddedMaxFileBytes = 256 * 1024 * 1024
	macEmbeddedMaxMetaBytes = 2 * 1024 * 1024
	macEmbeddedTotalBudget  = 512 * 1024 * 1024
)

type macInstalledBundle struct {
	Path     string
	BundleID string
}

var macOwnerStopWords = map[string]struct{}{
	// Reverse-DNS TLDs and generic domain labels
	"com": {}, "org": {}, "net": {}, "edu": {}, "gov": {}, "app": {}, "dev": {},
	"info": {}, "biz": {}, "xyz": {}, "pro": {}, "cloud": {}, "tech": {},
	"software": {}, "tools": {}, "games": {}, "studio": {}, "design": {},
	"online": {}, "site": {}, "name": {}, "local": {}, "group": {}, "www": {},
	// Generic product/component words
	"desktop": {}, "client": {}, "helper": {}, "agent": {}, "daemon": {},
	"service": {}, "services": {}, "updater": {}, "launcher": {}, "installer": {},
	"uninstaller": {}, "monitor": {}, "renderer": {}, "plugin": {}, "plugins": {},
	"extension": {}, "extensions": {}, "widget": {}, "widgets": {}, "framework": {},
	"runtime": {}, "macos": {}, "mac": {}, "osx": {}, "darwin": {}, "apple": {},
	"win": {}, "windows": {}, "linux": {}, "universal": {}, "arm64": {}, "x64": {},
	"beta": {}, "alpha": {}, "nightly": {}, "canary": {}, "preview": {},
	"insider": {}, "insiders": {}, "release": {}, "stable": {}, "next": {},
	"prod": {}, "test": {}, "demo": {}, "debug": {}, "main": {}, "core": {},
	"base": {}, "common": {}, "shared": {}, "data": {}, "cache": {}, "caches": {},
	"logs": {}, "log": {}, "config": {}, "settings": {}, "prefs": {}, "sync": {},
	"auth": {}, "login": {}, "menu": {}, "tray": {}, "bar": {}, "player": {},
	"browser": {}, "editor": {}, "viewer": {}, "manager": {}, "server": {},
	"terminal": {}, "shell": {}, "cli": {}, "gui": {}, "api": {}, "sdk": {},
	"lib": {}, "pkg": {}, "bin": {}, "run": {}, "svc": {}, "tmp": {}, "old": {},
	"new": {}, "rev": {}, "inc": {}, "ltd": {}, "llc": {}, "corp": {}, "labs": {},
	"lab": {}, "hub": {}, "box": {}, "kit": {}, "one": {}, "std": {}, "sys": {},
	"usr": {}, "web": {},
	// Shared hosting / large multi-product vendors (pre-filter noise only)
	"github": {}, "gitlab": {}, "bitbucket": {}, "sourceforge": {}, "google": {},
	"microsoft": {}, "adobe": {}, "jetbrains": {}, "mozilla": {}, "chromium": {},
	"electron": {}, "oracle": {}, "amazon": {}, "tencent": {}, "alibaba": {},
	"bytedance": {}, "meta": {}, "facebook": {}, "apache": {}, "eclipse": {},
	"freedesktop": {}, "gnome": {}, "kde": {}, "open": {}, "free": {},
	"public": {}, "private": {},
}

func macAddOwnerToken(dst map[string]struct{}, token string) {
	token = strings.ToLower(strings.TrimSpace(token))
	if len(token) < 3 {
		return
	}
	if _, stop := macOwnerStopWords[token]; stop {
		return
	}
	allDigits := true
	for i := 0; i < len(token); i++ {
		if token[i] < '0' || token[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return
	}
	dst[token] = struct{}{}
}

func macSplitCamelTokens(dst map[string]struct{}, word string) {
	if len(word) < 3 {
		return
	}
	start := 0
	for i := 1; i < len(word); i++ {
		prev, cur := word[i-1], word[i]
		boundary := (prev >= 'a' && prev <= 'z' && cur >= 'A' && cur <= 'Z') ||
			(prev >= 'A' && prev <= 'Z' && cur >= 'A' && cur <= 'Z' && i+1 < len(word) && word[i+1] >= 'a' && word[i+1] <= 'z')
		if boundary {
			macAddOwnerToken(dst, word[start:i])
			start = i
		}
	}
	if start > 0 {
		macAddOwnerToken(dst, word[start:])
	}
}

func macOwnerProductTokens(values ...string) map[string]struct{} {
	tokens := map[string]struct{}{}
	for _, raw := range values {
		for _, dotPart := range strings.Split(raw, ".") {
			if dotPart == "" {
				continue
			}
			var joined strings.Builder
			for _, part := range strings.FieldsFunc(dotPart, func(r rune) bool {
				return r == '-' || r == '_' || r == ' ' || r == '/' || r == '+'
			}) {
				macAddOwnerToken(tokens, part)
				macSplitCamelTokens(tokens, part)
				for i := 0; i < len(part); i++ {
					c := part[i]
					if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
						joined.WriteByte(c)
					}
				}
			}
			if joined.Len() >= 4 {
				macAddOwnerToken(tokens, joined.String())
			}
		}
	}
	return tokens
}

func macTokensOverlap(a, b map[string]struct{}) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for token := range a {
		if _, ok := b[token]; ok {
			return true
		}
	}
	return false
}

// macSupplementEmbeddedOwners checks whether any candidate orphan bundle ID is
// literally embedded in an installed .app bundle (for example Tauri/native apps
// whose runtime data identifier differs from Info.plist's CFBundleIdentifier).
// Token overlap is strictly a pre-filter so unrelated binaries are never read;
// ownership is only credited when the exact reverse-DNS identifier is found
// inside a live installed bundle's metadata or executable.
func macSupplementEmbeddedOwners(ctx context.Context, owners []string, installed map[string]struct{}, bundles []macInstalledBundle, budget int64) {
	if len(owners) == 0 || len(bundles) == 0 {
		return
	}
	if budget <= 0 {
		budget = macEmbeddedTotalBudget
	}
	candidateTokens := map[string]map[string]struct{}{}
	for _, raw := range owners {
		id := strings.ToLower(strings.TrimSpace(raw))
		if id == "" || !ValidBundleID(id) {
			continue
		}
		if _, already := installed[id]; already {
			continue
		}
		if _, seen := candidateTokens[id]; seen {
			continue
		}
		tokens := macOwnerProductTokens(id)
		if len(tokens) > 0 {
			candidateTokens[id] = tokens
		}
	}
	if len(candidateTokens) == 0 {
		return
	}
	remainingBudget := budget
	for _, bundle := range bundles {
		if ctx.Err() != nil || len(candidateTokens) == 0 || remainingBudget <= 0 {
			return
		}
		appName := strings.TrimSuffix(filepath.Base(bundle.Path), ".app")
		appTokens := macOwnerProductTokens(appName, bundle.BundleID)
		if len(appTokens) == 0 {
			continue
		}
		var matched []string
		for id, tokens := range candidateTokens {
			if macTokensOverlap(tokens, appTokens) {
				matched = append(matched, id)
			}
		}
		if len(matched) == 0 {
			continue
		}
		slices.Sort(matched)
		found, used := macBundleContainsIDs(ctx, bundle.Path, matched, remainingBudget)
		remainingBudget -= used
		for _, id := range found {
			installed[id] = struct{}{}
			delete(candidateTokens, id)
		}
	}
}

func macBundleContainsIDs(ctx context.Context, bundlePath string, ids []string, budget int64) ([]string, int64) {
	if len(ids) == 0 || budget <= 0 {
		return nil, 0
	}
	pending := make([][]byte, 0, len(ids))
	for _, id := range ids {
		pending = append(pending, []byte(id))
	}
	var found []string
	var used int64
	scanFile := func(path string, maxBytes int64) {
		if ctx.Err() != nil || len(pending) == 0 || used >= budget {
			return
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return
		}
		limit := min(maxBytes, budget-used)
		if limit <= 0 || info.Size() > maxBytes {
			return
		}
		hits, readBytes := macSearchFileASCIIFold(ctx, path, pending, limit)
		used += readBytes
		if len(hits) == 0 {
			return
		}
		hitSet := make(map[string]struct{}, len(hits))
		for _, h := range hits {
			hitSet[h] = struct{}{}
			found = append(found, h)
		}
		pending = slices.DeleteFunc(pending, func(needle []byte) bool {
			_, ok := hitSet[string(needle)]
			return ok
		})
	}

	contents := filepath.Join(bundlePath, "Contents")
	scanFile(filepath.Join(contents, "Info.plist"), macEmbeddedMaxMetaBytes)
	scanFile(filepath.Join(contents, "Resources", "app", "package.json"), macEmbeddedMaxMetaBytes)
	for _, sub := range []string{"Library/LoginItems", "XPCServices", "PlugIns"} {
		if ctx.Err() != nil || len(pending) == 0 || used >= budget {
			return found, used
		}
		subRoot := filepath.Join(contents, filepath.FromSlash(sub))
		scanned := 0
		_ = filepath.WalkDir(subRoot, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil || len(pending) == 0 || used >= budget {
				return fs.SkipAll
			}
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(subRoot, path)
			if entry.IsDir() && len(strings.Split(rel, string(filepath.Separator))) >= 4 {
				return filepath.SkipDir
			}
			if entry.Type().IsRegular() && entry.Name() == "Info.plist" {
				scanned++
				if scanned > 64 {
					return fs.SkipAll
				}
				scanFile(path, macEmbeddedMaxMetaBytes)
			}
			return nil
		})
	}
	if ctx.Err() != nil || len(pending) == 0 || used >= budget {
		return found, used
	}
	macosDir := filepath.Join(contents, "MacOS")
	entries, err := os.ReadDir(macosDir)
	if err == nil {
		for _, entry := range entries {
			if ctx.Err() != nil || len(pending) == 0 || used >= budget {
				break
			}
			if entry.Type().IsRegular() {
				scanFile(filepath.Join(macosDir, entry.Name()), macEmbeddedMaxFileBytes)
			}
		}
	}
	return found, used
}

// macSearchFileASCIIFold streams path once in bounded chunks, folding ASCII
// uppercase bytes in place, and reports which lowercased needles appear in it.
func macSearchFileASCIIFold(ctx context.Context, path string, needles [][]byte, limit int64) ([]string, int64) {
	if len(needles) == 0 || limit <= 0 {
		return nil, 0
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0
	}
	defer file.Close()

	maxLen := 0
	remaining := make([][]byte, len(needles))
	copy(remaining, needles)
	for _, n := range remaining {
		if len(n) > maxLen {
			maxLen = len(n)
		}
	}
	if maxLen == 0 {
		return nil, 0
	}
	overlap := maxLen - 1
	buf := make([]byte, overlap+macEmbeddedChunkBytes)
	carry := 0
	var totalRead int64
	var found []string

	for ctx.Err() == nil && len(remaining) > 0 && totalRead < limit {
		toRead := len(buf) - carry
		if int64(toRead) > limit-totalRead {
			toRead = int(limit - totalRead)
		}
		n, readErr := file.Read(buf[carry : carry+toRead])
		if n > 0 {
			totalRead += int64(n)
			fresh := buf[carry : carry+n]
			for i, b := range fresh {
				if b >= 'A' && b <= 'Z' {
					fresh[i] = b + ('a' - 'A')
				}
			}
			window := buf[:carry+n]
			for i := 0; i < len(remaining); {
				if bytes.Index(window, remaining[i]) >= 0 {
					found = append(found, string(remaining[i]))
					remaining[i] = remaining[len(remaining)-1]
					remaining = remaining[:len(remaining)-1]
				} else {
					i++
				}
			}
			if len(remaining) == 0 {
				break
			}
			keep := min(carry+n, overlap)
			copy(buf[:keep], buf[carry+n-keep:carry+n])
			carry = keep
		}
		if readErr == io.EOF || readErr != nil {
			break
		}
	}
	return found, totalRead
}

func macCollectInstalledBundles(ctx context.Context, home string, records map[string][]string, probes ...macDiskImageProbe) []macInstalledBundle {
	var diskImage macDiskImageProbe
	if len(probes) > 0 && probes[0] != nil {
		diskImage = probes[0]
	} else {
		diskImage = macDiskImageProbeFor(ctx)
	}
	byCanonical := map[string]macInstalledBundle{}
	add := func(path, id string) {
		if ctx.Err() != nil || !macInstalledLocation(path, home, diskImage) {
			return
		}
		canonical := filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			canonical = resolved
		}
		if existing, ok := byCanonical[canonical]; ok {
			if existing.BundleID == "" && id != "" {
				existing.BundleID = strings.ToLower(id)
				byCanonical[canonical] = existing
			}
			return
		}
		byCanonical[canonical] = macInstalledBundle{Path: canonical, BundleID: strings.ToLower(id)}
	}
	for id, paths := range records {
		if ctx.Err() != nil {
			break
		}
		for _, path := range paths {
			add(path, id)
		}
	}
	for _, root := range macAppRoots(home) {
		if ctx.Err() != nil {
			break
		}
		entries, err := os.ReadDir(root.path)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) == ".app" {
				add(filepath.Join(root.path, entry.Name()), "")
			}
		}
	}
	bundles := make([]macInstalledBundle, 0, len(byCanonical))
	for _, bundle := range byCanonical {
		bundles = append(bundles, bundle)
	}
	slices.SortFunc(bundles, func(a, b macInstalledBundle) int {
		return strings.Compare(a.Path, b.Path)
	})
	return bundles
}
