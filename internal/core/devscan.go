package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
)

type CodeRoot struct {
	Path     string
	MaxDepth int
}

// CodeRoots takes trusted user/volume roots; it never substitutes the elevated
// process's home. Volume acquisition remains the platform's responsibility.
func CodeRoots(home string, volumes []diskindex.VolumeID) []CodeRoot {
	names := []string{"code", "dev", "src", "source", "projects", "project", "repos", "repo", "work", "workspace", "workspaces", "git", "github", "gitee", "developer"}
	var roots []CodeRoot
	add := func(path string, depth int) {
		if md, err := os.Lstat(path); err == nil && md.IsDir() && !cleaner.IsLink(md) {
			roots = append(roots, CodeRoot{path, depth})
		}
	}
	if home != "" {
		for _, name := range names {
			add(filepath.Join(home, name), 6)
		}
		add(home, 2)
	}
	for _, volume := range volumes {
		if _, ok := volume.DriveLetter(); ok {
			for _, name := range names {
				add(filepath.Join(volume.MountPoint(), name), 6)
			}
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].Path < roots[j].Path })
	return slices.CompactFunc(roots, func(a, b CodeRoot) bool { return a.Path == b.Path })
}

func buildCandidateAllowed(path string, marker rules.BuildMarker) bool {
	return buildCandidateAllowedWith(path, marker, os.Stat)
}

func buildCandidateAllowedWith(path string, marker rules.BuildMarker, stat func(string) (os.FileInfo, error)) bool {
	if stat == nil {
		stat = os.Stat
	}
	if cleaner.IsProtectedResidualPath(path) || cleaner.DevelopmentInstallationLexical(path) {
		return false
	}
	parent := filepath.Dir(path)
	switch marker.Dir {
	case "node_modules", ".next", ".nuxt", ".svelte-kit", ".angular", "dist":
		if marker.Dir == "dist" {
			// Check src/ before opening and parsing package.json.
			md, err := stat(filepath.Join(parent, "src"))
			if err != nil || !md.IsDir() {
				return false
			}
		}
		file, err := os.Open(filepath.Join(parent, "package.json"))
		if err != nil {
			return false
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
		if err != nil || len(data) > 1024*1024 {
			return false
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
			return false
		}
		if marker.Dir == "dist" {
			var manifest struct {
				Scripts map[string]json.RawMessage `json:"scripts"`
			}
			if json.Unmarshal(trimmed, &manifest) != nil {
				return false
			}
			var build string
			if rawBuild, ok := manifest.Scripts["build"]; !ok || json.Unmarshal(rawBuild, &build) != nil {
				return false
			}
			if strings.TrimSpace(build) == "" {
				return false
			}
		}
	case ".venv", "venv":
		md, err := stat(filepath.Join(path, "pyvenv.cfg"))
		if err != nil || !md.Mode().IsRegular() {
			return false
		}
	}
	return !cleaner.DevelopmentInstallationAncestors(path, stat)
}

// treeNamesCacheDirTag is the indexed channel's name check. Rust opens
// CACHEDIR.TAG only after the in-memory tree already lists that file.
// A directory the tree does not name is not a tag, so the scan must not
// CreateFile it. The walk channel has no tree and still opens the file.
func treeNamesCacheDirTag(tree *diskindex.SizeTree, dir uint32) bool {
	return tree.HasCacheDirTagFile(dir)
}

// asciiEqFold matches Rust's eq_ignore_ascii_case. Marker and skip names are
// ASCII; unicode EqualFold on every directory dominated the indexed walk.
func asciiEqFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// hasCacheDirectoryTag opens before confining: almost every directory has no
// tag, and confining first stats the whole ancestor chain for each of them.
// The opened handle must be the confined file, so a swap after the open fails.
func hasCacheDirectoryTag(anchor, dir string) bool {
	path := filepath.Join(dir, "CACHEDIR.TAG")
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	if ok, err := rules.ConfinedRuleFile(anchor, path); !ok || err != nil {
		return false
	}
	opened, err := file.Stat()
	if err != nil {
		return false
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(opened, current) {
		return false
	}
	const signature = "Signature: 8a477f597d28d172789f06886806bc55"
	var data [len(signature)]byte
	_, err = io.ReadFull(file, data[:])
	return err == nil && string(data[:]) == signature
}

func buildSiblingMatches(files []string, required []string) bool {
	if len(required) == 0 {
		return true
	}
	for _, want := range required {
		want = strings.ToLower(want)
		for _, file := range files {
			if strings.HasPrefix(want, ".") {
				if strings.ToLower(filepath.Ext(file)) == want && len(file) > len(want) {
					return true
				}
			} else if strings.EqualFold(want, file) {
				return true
			}
		}
	}
	return false
}

// DiscoverBuildArtifacts shares live project/install evidence across indexed
// and bounded walking channels. Passing a tree reuses its measurements; it does
// not acquire a native index. A hit (even one refused by evidence) stops descent.
func DiscoverBuildArtifacts(ctx context.Context, s *rules.RuleSnapshot, roots []CodeRoot, tree *diskindex.SizeTree) []ScanItem {
	return discoverBuildArtifacts(ctx, s, roots, tree, nil)
}

func discoverBuildArtifacts(ctx context.Context, s *rules.RuleSnapshot, roots []CodeRoot, tree *diskindex.SizeTree, covered func(string) bool) []ScanItem {
	if ctx.Err() != nil || s.Definition("build") == nil {
		return nil
	}
	// Every hit has the same rule and scope; freeze the bundle once, while
	// each hit still captures its own identity and execution plan.
	ref := NewRuleRef(s, "build", "")
	rule := ref.snapshot.Definition("build")
	if tree != nil {
		depth := int(^uint(0) >> 1)
		if runtime.GOOS == "windows" {
			depth = 12
		}
		return discoverIndexed(ctx, ref, rule, tree, depth)
	}
	return discoverWalked(ctx, ref, rule, roots, covered)
}

type walkHit struct {
	anchor, path string
	marker       rules.BuildMarker
}

// walkCollector owns one code root. Ancestor evidence is memoized for that
// walk only; each hit is confined again without the memo before measurement.
type walkCollector struct {
	ctx     context.Context
	rule    *rules.RuleDefinition
	anchor  string
	io      *discoverIO
	hits    []walkHit
	covered func(string) bool
}

func (w *walkCollector) collect(dir string, depth, maxDepth int) {
	if w.ctx.Err() != nil || depth > maxDepth || (w.covered != nil && w.covered(dir)) {
		return
	}
	if ok, err := rules.ConfinedRulePathWith(w.anchor, dir, false, w.io.Lstat, w.io.Eval); !ok || err != nil {
		return
	}
	file, err := os.Open(dir)
	if err != nil {
		return
	}
	var children []ruleChild
	var files []string
	for w.ctx.Err() == nil {
		batch, err := file.ReadDir(128)
		if err != nil && err != io.EOF {
			break
		}
		for _, entry := range batch {
			md, statErr := entry.Info()
			if statErr != nil || cleaner.IsLink(md) {
				continue
			}
			if md.IsDir() {
				children = append(children, ruleChild{filepath.Join(dir, entry.Name()), entry.Name(), true})
			} else if md.Mode().IsRegular() {
				files = append(files, entry.Name())
			}
		}
		if err == io.EOF {
			break
		}
	}
	_ = file.Close()
	for _, child := range children {
		if w.ctx.Err() != nil {
			return
		}
		// Indexed discovery already visited covered branches. Unknown or
		// missing branches retain the original live evidence and depth limit.
		if w.covered != nil && w.covered(child.path) {
			continue
		}
		lower := strings.ToLower(child.name)
		if skippedBuildDir(lower) {
			continue
		}
		var marker *rules.BuildMarker
		for i := range w.rule.Markers {
			m := &w.rule.Markers[i]
			if m.Dir == lower && buildSiblingMatches(files, m.SiblingAny) {
				marker = m
				break
			}
		}
		if marker == nil && stopsWithoutBuildSibling(lower) {
			continue
		}
		if marker == nil && hasCacheDirectoryTag(w.anchor, child.path) {
			marker = &rules.BuildMarker{Dir: "<cachedir>", Zh: "缓存目录（CACHEDIR.TAG）", En: "Cache directory (CACHEDIR.TAG)"}
		}
		if marker == nil {
			w.collect(child.path, depth+1, maxDepth)
			continue
		}
		if buildCandidateAllowedWith(child.path, *marker, w.io.Stat) {
			w.hits = append(w.hits, walkHit{w.anchor, child.path, *marker})
		}
	}
}

// discoverWalked collects code roots concurrently and measures hits on one
// shared worker budget, as Rust does with rayon. Output follows root order.
func discoverWalked(ctx context.Context, ref RuleRef, rule *rules.RuleDefinition, roots []CodeRoot, covered func(string) bool) []ScanItem {
	workers := max(1, runtime.GOMAXPROCS(0))
	perRoot := make([][]walkHit, len(roots))
	boundedEach(ctx, len(roots), workers, func(i int) {
		w := walkCollector{ctx: ctx, rule: rule, anchor: roots[i].Path, io: &discoverIO{}, covered: covered}
		w.collect(roots[i].Path, 0, roots[i].MaxDepth)
		perRoot[i] = w.hits
	})
	seen := map[string]bool{}
	var hits []walkHit
	for _, list := range perRoot {
		for _, hit := range list {
			if key := cleaner.Norm(hit.path); !seen[key] {
				seen[key] = true
				hits = append(hits, hit)
			}
		}
	}
	items := make([]*ScanItem, len(hits))
	slots := make(chan struct{}, workers)
	boundedEach(ctx, len(hits), workers, func(i int) {
		hit := hits[i]
		if ok, err := rules.ConfinedRulePath(hit.anchor, hit.path); !ok || err != nil {
			return
		}
		identity, ok := cleaner.CaptureIdentity(hit.path)
		if !ok {
			return
		}
		measurement, ok := diskindex.MeasurePathShared(ctx, hit.path, slots)
		if !ok || measurement.Size == 0 {
			return
		}
		parts := strings.Split(filepath.ToSlash(hit.path), "/")
		short := strings.Join(parts[max(0, len(parts)-3):], `\`)
		if len(parts) > 3 {
			short = `…\` + short
		}
		item := ScanItem{Rule: ref, Path: hit.path, Operation: Operation{Kind: OpTree}, Disposal: cleaner.Permanent, Category: DevBuild, Label: NewText(hit.marker.Zh+" · "+short, hit.marker.En+" · "+short), Size: measurement.Size, FileCount: measurement.Files, LastModified: measurement.NewestMtime, Identity: &identity}
		frozen := item.FreezePlan()
		items[i] = &frozen
	})
	var out []ScanItem
	for _, item := range items {
		if item != nil {
			out = append(out, *item)
		}
	}
	return out
}

// BoundedEach runs fn for 0..n-1 on at most workers goroutines and stops
// handing out indices once ctx is cancelled.
func BoundedEach(ctx context.Context, n, workers int, fn func(int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(n, workers) {
		wg.Go(func() {
			for i := range next {
				fn(i)
			}
		})
	}
	for i := 0; i < n && ctx.Err() == nil; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

func boundedEach(ctx context.Context, n, workers int, fn func(int)) {
	BoundedEach(ctx, n, workers, fn)
}

type indexedCandidate struct {
	idx    uint32
	path   string
	marker *rules.BuildMarker
}

// discoverIndexed walks directory edges in memory first, then validates live
// build-artifact candidates concurrently while preserving deterministic DFS
// output order. File nodes stay out of this loop: the tag bitset is one
// sequential pass, and sibling names are read only after a directory name
// matches a marker.
func discoverIndexed(ctx context.Context, ref RuleRef, rule *rules.RuleDefinition, tree *diskindex.SizeTree, maxDepth int) []ScanItem {
	if ctx.Err() != nil {
		return nil
	}
	anchor := tree.Volume().MountPoint()
	lead, filterLead := markerLeadBytes(rule.Markers)
	csr, tags, heap := tree.BuildDiscoveryIndex()
	pathCache := map[uint32]string{}
	seenPaths := map[string]bool{}
	var candidates []indexedCandidate
	var walk func(uint32, int)
	visit := func(dir, child uint32, depth int) {
		marker, action := classifyIndexedDir(tree, dir, child, rule.Markers, filterLead, &lead)
		if action == indexedDirSkip {
			return
		}
		if marker == nil && action == indexedDirStop {
			return
		}
		if marker == nil && tagBit(tags, child) {
			path := tree.PathOfWith(child, pathCache)
			if hasCacheDirectoryTag(anchor, path) {
				marker = &rules.BuildMarker{Dir: "<cachedir>", Zh: "缓存目录（CACHEDIR.TAG）", En: "Cache directory (CACHEDIR.TAG)"}
			}
		}
		if marker == nil {
			walk(child, depth+1)
			return
		}
		// Skip empty or lexically excluded directories before queueing disk I/O.
		if !tree.Valid(child) || tree.SizeOf(child) == 0 {
			return
		}
		path := tree.PathOfWith(child, pathCache)
		if cleaner.IsProtectedResidualPath(path) || cleaner.DevelopmentInstallationLexical(path) {
			return
		}
		norm := cleaner.Norm(path)
		if seenPaths[norm] {
			return
		}
		seenPaths[norm] = true
		candidates = append(candidates, indexedCandidate{idx: child, path: path, marker: marker})
	}
	walk = func(dir uint32, depth int) {
		if ctx.Err() != nil || depth > maxDepth {
			return
		}
		if heap {
			for _, child := range csr.Children(dir) {
				if ctx.Err() != nil {
					return
				}
				visit(dir, child, depth)
			}
			return
		}
		tree.ForEachChildDir(dir, func(child uint32) bool {
			if ctx.Err() != nil {
				return false
			}
			visit(dir, child, depth)
			return true
		})
	}
	walk(tree.Root(), 0)
	if len(candidates) == 0 || ctx.Err() != nil {
		return nil
	}
	ioCache := &discoverIO{}
	results := make([]*ScanItem, len(candidates))
	workers := min(8, max(1, runtime.GOMAXPROCS(0)))
	if len(candidates) <= 4 || workers <= 1 {
		for i, c := range candidates {
			if ctx.Err() != nil {
				break
			}
			if item, hit := acceptBuildHit(ref, tree, anchor, c.path, c.idx, c.marker, ioCache); hit {
				results[i] = &item
			}
		}
	} else {
		boundedEach(ctx, len(candidates), workers, func(i int) {
			c := candidates[i]
			if item, hit := acceptBuildHit(ref, tree, anchor, c.path, c.idx, c.marker, ioCache); hit {
				results[i] = &item
			}
		})
	}
	out := make([]ScanItem, 0, len(candidates))
	for _, item := range results {
		if item != nil {
			out = append(out, *item)
		}
	}
	return out
}

func tagBit(tags []uint64, idx uint32) bool {
	word := idx >> 6
	if int(word) >= len(tags) {
		return false
	}
	return tags[word]&(1<<(idx&63)) != 0
}

func markerLeadBytes(markers []rules.BuildMarker) (lead [256]bool, use bool) {
	use = true
	for i := range markers {
		dir := markers[i].Dir
		if dir == "" {
			return [256]bool{}, false
		}
		lead[dir[0]] = true
		switch {
		case dir[0] >= 'a' && dir[0] <= 'z':
			lead[dir[0]-'a'+'A'] = true
		case dir[0] >= 'A' && dir[0] <= 'Z':
			lead[dir[0]-'A'+'a'] = true
		}
	}
	return lead, use
}

type indexedDirAction uint8

const (
	indexedDirDescend indexedDirAction = iota
	indexedDirSkip
	indexedDirStop
)

// classifyIndexedDir classifies live directory names zero-copy via MatchNodeName.
func classifyIndexedDir(tree *diskindex.SizeTree, parent, child uint32, markers []rules.BuildMarker, filterLead bool, lead *[256]bool) (*rules.BuildMarker, indexedDirAction) {
	var skip, stop bool
	var matched [4]int
	matchedN := 0
	var extra []int
	recordMarker := func(idx int) {
		if matchedN < len(matched) {
			matched[matchedN] = idx
			matchedN++
		} else {
			extra = append(extra, idx)
		}
	}
	tree.MatchNodeName(child, func(name []byte) bool {
		if skippedBuildDirBytes(name) || ntfsMetaDirBytes(child, name) {
			skip = true
			return false
		}
		if !filterLead || (len(name) > 0 && lead[name[0]]) {
			for i := range markers {
				if len(markers[i].Dir) == len(name) && diskindex.ASCIIEqFoldBytes(name, markers[i].Dir) {
					recordMarker(i)
				}
			}
		}
		if stopsWithoutBuildSiblingBytes(name) {
			stop = true
		}
		return false
	}, func(name string) bool {
		if skippedBuildDir(name) || ntfsMetaDir(child, name) {
			skip = true
			return false
		}
		if !filterLead || (name != "" && lead[name[0]]) {
			for i := range markers {
				if len(markers[i].Dir) == len(name) && asciiEqFold(name, markers[i].Dir) {
					recordMarker(i)
				}
			}
		}
		if stopsWithoutBuildSibling(name) {
			stop = true
		}
		return false
	})
	if skip {
		return nil, indexedDirSkip
	}
	for i := 0; i < matchedN; i++ {
		m := &markers[matched[i]]
		if treeSiblingsMatch(tree, parent, m.SiblingAny) {
			return m, indexedDirDescend
		}
	}
	for _, idx := range extra {
		m := &markers[idx]
		if treeSiblingsMatch(tree, parent, m.SiblingAny) {
			return m, indexedDirDescend
		}
	}
	if stop {
		return nil, indexedDirStop
	}
	return nil, indexedDirDescend
}

func skippedBuildDirBytes(name []byte) bool {
	if len(name) > 4 && diskindex.ASCIIEqFoldBytes(name[len(name)-4:], ".app") {
		return true
	}
	switch len(name) {
	case 3:
		return diskindex.ASCIIEqFoldBytes(name, ".hg")
	case 4:
		return diskindex.ASCIIEqFoldBytes(name, ".git") || diskindex.ASCIIEqFoldBytes(name, ".svn") || diskindex.ASCIIEqFoldBytes(name, ".nvm") || diskindex.ASCIIEqFoldBytes(name, ".fnm")
	case 6:
		return diskindex.ASCIIEqFoldBytes(name, ".volta")
	case 7:
		return diskindex.ASCIIEqFoldBytes(name, "appdata") || diskindex.ASCIIEqFoldBytes(name, "windows")
	case 9:
		return diskindex.ASCIIEqFoldBytes(name, "anaconda3")
	case 10:
		return diskindex.ASCIIEqFoldBytes(name, "miniconda3") || diskindex.ASCIIEqFoldBytes(name, "miniforge3")
	case 11:
		return diskindex.ASCIIEqFoldBytes(name, "programdata") || diskindex.ASCIIEqFoldBytes(name, ".npm-global")
	case 12:
		return diskindex.ASCIIEqFoldBytes(name, "$recycle.bin") || diskindex.ASCIIEqFoldBytes(name, "onedrivetemp")
	case 13:
		return diskindex.ASCIIEqFoldBytes(name, "program files")
	case 19:
		return diskindex.ASCIIEqFoldBytes(name, "program files (x86)")
	case 25:
		return diskindex.ASCIIEqFoldBytes(name, "system volume information")
	default:
		return false
	}
}

func stopsWithoutBuildSiblingBytes(name []byte) bool {
	switch len(name) {
	case 4:
		return diskindex.ASCIIEqFoldBytes(name, "venv")
	case 5:
		return diskindex.ASCIIEqFoldBytes(name, ".venv")
	case 12:
		return diskindex.ASCIIEqFoldBytes(name, "node_modules")
	default:
		return false
	}
}

func ntfsMetaDirBytes(_ uint32, name []byte) bool {
	if len(name) == 1 && name[0] == '.' {
		return true
	}
	if len(name) == 0 {
		return false
	}
	c := name[0]
	if c != '$' && c != 'D' && c != 'd' && c != 'P' && c != 'p' && c != 'H' && c != 'h' && c != 'S' && c != 's' {
		return false
	}
	if len(name) >= 4 && diskindex.ASCIIEqFoldBytes(name[:4], "$mft") {
		return true
	}
	if len(name) >= 13 && diskindex.ASCIIEqFoldBytes(name[:13], "dumpstack.log") {
		return true
	}
	switch len(name) {
	case 5:
		return diskindex.ASCIIEqFoldBytes(name, "$boot")
	case 7:
		return diskindex.ASCIIEqFoldBytes(name, "$volume") || diskindex.ASCIIEqFoldBytes(name, "$bitmap") || diskindex.ASCIIEqFoldBytes(name, "$secure") || diskindex.ASCIIEqFoldBytes(name, "$upcase") || diskindex.ASCIIEqFoldBytes(name, "$extend")
	case 8:
		return diskindex.ASCIIEqFoldBytes(name, "$logfile") || diskindex.ASCIIEqFoldBytes(name, "$attrdef") || diskindex.ASCIIEqFoldBytes(name, "$badclus")
	case 12:
		return diskindex.ASCIIEqFoldBytes(name, "pagefile.sys") || diskindex.ASCIIEqFoldBytes(name, "hiberfil.sys") || diskindex.ASCIIEqFoldBytes(name, "swapfile.sys")
	case 25:
		return diskindex.ASCIIEqFoldBytes(name, "system volume information")
	default:
		return false
	}
}

func skippedBuildDir(name string) bool {
	if len(name) > 4 && asciiEqFold(name[len(name)-4:], ".app") {
		return true
	}
	switch len(name) {
	case 3:
		return asciiEqFold(name, ".hg")
	case 4:
		return asciiEqFold(name, ".git") || asciiEqFold(name, ".svn") || asciiEqFold(name, ".nvm") || asciiEqFold(name, ".fnm")
	case 6:
		return asciiEqFold(name, ".volta")
	case 7:
		return asciiEqFold(name, "appdata") || asciiEqFold(name, "windows")
	case 9:
		return asciiEqFold(name, "anaconda3")
	case 10:
		return asciiEqFold(name, "miniconda3") || asciiEqFold(name, "miniforge3")
	case 11:
		return asciiEqFold(name, "programdata") || asciiEqFold(name, ".npm-global")
	case 12:
		return asciiEqFold(name, "$recycle.bin") || asciiEqFold(name, "onedrivetemp")
	case 13:
		return asciiEqFold(name, "program files")
	case 19:
		return asciiEqFold(name, "program files (x86)")
	case 25:
		return asciiEqFold(name, "system volume information")
	default:
		return false
	}
}

func stopsWithoutBuildSibling(name string) bool {
	switch len(name) {
	case 4:
		return asciiEqFold(name, "venv")
	case 5:
		return asciiEqFold(name, ".venv")
	case 12:
		return asciiEqFold(name, "node_modules")
	default:
		return false
	}
}

// ntfsMetaDir excludes NTFS metadata directories independently of slot number,
// since v7 cache compaction renumbers ordinary $-prefixed directories below 16.
func ntfsMetaDir(_ uint32, name string) bool {
	if name == "." {
		return true
	}
	if name == "" {
		return false
	}
	c := name[0]
	if c != '$' && c != 'D' && c != 'd' && c != 'P' && c != 'p' && c != 'H' && c != 'h' && c != 'S' && c != 's' {
		return false
	}
	if len(name) >= 4 && asciiEqFold(name[:4], "$mft") {
		return true
	}
	if len(name) >= 13 && asciiEqFold(name[:13], "dumpstack.log") {
		return true
	}
	switch len(name) {
	case 5:
		return asciiEqFold(name, "$boot")
	case 7:
		return asciiEqFold(name, "$volume") || asciiEqFold(name, "$bitmap") || asciiEqFold(name, "$secure") || asciiEqFold(name, "$upcase") || asciiEqFold(name, "$extend")
	case 8:
		return asciiEqFold(name, "$logfile") || asciiEqFold(name, "$attrdef") || asciiEqFold(name, "$badclus")
	case 12:
		return asciiEqFold(name, "pagefile.sys") || asciiEqFold(name, "hiberfil.sys") || asciiEqFold(name, "swapfile.sys")
	case 25:
		return asciiEqFold(name, "system volume information")
	default:
		return false
	}
}

func treeSiblingsMatch(tree *diskindex.SizeTree, dir uint32, required []string) bool {
	if len(required) == 0 {
		return true
	}
	if tree == nil || int(dir) >= tree.NodeCount() {
		return false
	}
	return tree.AnyChildFileMatches(dir, func(name []byte) bool {
		for _, want := range required {
			ext := len(want) > 0 && want[0] == '.'
			if siblingNameMatchBytes(name, want, ext) {
				return true
			}
		}
		return false
	}, func(name string) bool {
		for _, want := range required {
			ext := len(want) > 0 && want[0] == '.'
			if siblingNameMatch(name, want, ext) {
				return true
			}
		}
		return false
	})
}

func siblingNameMatch(name, want string, ext bool) bool {
	if ext {
		return len(name) > len(want) && asciiEqFold(filepath.Ext(name), want)
	}
	return asciiEqFold(name, want)
}

func siblingNameMatchBytes(name []byte, want string, ext bool) bool {
	if ext {
		return len(name) > len(want) && diskindex.ASCIIEqFoldBytes(bytesPathExt(name), want)
	}
	return diskindex.ASCIIEqFoldBytes(name, want)
}

func bytesPathExt(name []byte) []byte {
	for i := len(name) - 1; i >= 0 && !os.IsPathSeparator(name[i]); i-- {
		if name[i] == '.' {
			return name[i:]
		}
	}
	return nil
}

// discoverIO remembers Lstat, Stat and EvalSymlinks for one indexed walk.
// Ancestor evidence does not change during that walk, and stating it again
// for every candidate was most of the discovery time. Concurrent candidate
// verification shares the cache safely under RWMutex.
type discoverIO struct {
	lstat, stat statMemo
	realMu      sync.RWMutex
	real        map[string]string
	realErr     map[string]error
}

type statMemo struct {
	mu   sync.RWMutex
	info map[string]os.FileInfo
	err  map[string]error
}

func (m *statMemo) call(path string, fn func(string) (os.FileInfo, error)) (os.FileInfo, error) {
	m.mu.RLock()
	if m.info != nil {
		if info, ok := m.info[path]; ok {
			m.mu.RUnlock()
			return info, nil
		}
	}
	if m.err != nil {
		if err, ok := m.err[path]; ok {
			m.mu.RUnlock()
			return nil, err
		}
	}
	m.mu.RUnlock()
	info, err := fn(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if m.err == nil {
			m.err = map[string]error{}
		}
		m.err[path] = err
		return nil, err
	}
	if m.info == nil {
		m.info = map[string]os.FileInfo{}
	}
	m.info[path] = info
	return info, nil
}

func (d *discoverIO) Lstat(path string) (os.FileInfo, error) {
	return d.lstat.call(path, rules.RuleLstat)
}
func (d *discoverIO) Stat(path string) (os.FileInfo, error) { return d.stat.call(path, os.Stat) }
func (d *discoverIO) Eval(path string) (string, error) {
	d.realMu.RLock()
	if d.real != nil {
		if resolved, ok := d.real[path]; ok {
			d.realMu.RUnlock()
			return resolved, nil
		}
	}
	if d.realErr != nil {
		if err, ok := d.realErr[path]; ok {
			d.realMu.RUnlock()
			return "", err
		}
	}
	d.realMu.RUnlock()
	resolved, err := filepath.EvalSymlinks(path)
	d.realMu.Lock()
	defer d.realMu.Unlock()
	if err != nil {
		if d.realErr == nil {
			d.realErr = map[string]error{}
		}
		d.realErr[path] = err
		return "", err
	}
	if d.real == nil {
		d.real = map[string]string{}
	}
	d.real[path] = resolved
	return resolved, nil
}

func acceptBuildHit(ref RuleRef, tree *diskindex.SizeTree, anchor, path string, idx uint32, marker *rules.BuildMarker, ioCache *discoverIO) (ScanItem, bool) {
	// Rust reads the in-memory directory total first and skips an empty
	// directory without opening package.json or stating the path.
	if !tree.Valid(idx) || tree.SizeOf(idx) == 0 {
		return ScanItem{}, false
	}
	if !buildCandidateAllowedWith(path, *marker, ioCache.Stat) {
		return ScanItem{}, false
	}
	if ok, err := rules.ConfinedRulePathWith(anchor, path, false, ioCache.Lstat, ioCache.Eval); !ok || err != nil {
		return ScanItem{}, false
	}
	identity, ok := cleaner.CaptureIdentityUsing(path, ioCache.Lstat)
	if !ok {
		return ScanItem{}, false
	}
	parts := strings.Split(filepath.ToSlash(path), "/")
	short := strings.Join(parts[max(0, len(parts)-3):], `\`)
	if len(parts) > 3 {
		short = `…\` + short
	}
	item := ScanItem{Rule: ref, Path: path, Operation: Operation{Kind: OpTree}, Disposal: cleaner.Permanent, Category: DevBuild, Label: NewText(marker.Zh+" · "+short, marker.En+" · "+short), Size: tree.SizeOf(idx), FileCount: tree.FileCountOf(idx), Identity: &identity}
	return item.FreezePlan(), true
}
