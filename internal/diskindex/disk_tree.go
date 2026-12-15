package diskindex

import (
	"context"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
	"weak"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

type VolumeID = platform.VolumeID

func VolumeFromMountPoint(mount string) VolumeID { return platform.VolumeFromMountPoint(mount) }
func VolumeFromMountPointWithLabel(mount, label string) VolumeID {
	return platform.VolumeFromMountPointWithLabel(mount, label)
}
func VolumeFromDriveLetter(letter byte) VolumeID {
	return platform.VolumeFromDriveLetter(letter)
}

type DirUsage struct {
	Path            string
	Size, FileCount uint64
}
type Node struct {
	Idx                      uint32
	Name                     string
	IsDir                    bool
	Size, FileCount, OwnSize uint64
}
type SearchHit struct {
	Path, Name  string
	IsDir       bool
	Size, Mtime uint64
}

const RootNode uint32 = 0

// TreeIndexEntry is a portable acquisition/persistence boundary, not a walk inventory.
// Used must be true for live slots. Directory Size is recomputed from descendants.
// Fields are ordered for 64-bit alignment with the string pointer first to minimize
// struct padding and GC pointer scan width.
type TreeIndexEntry struct {
	Name   string
	Size   uint64
	Mtime  uint64
	Parent uint32
	IsDir  bool
	Used   bool
}
type TreeSnapshotEntry struct {
	Path        string
	IsDir       bool
	Size, Mtime uint64
}
type treeSlot struct {
	TreeIndexEntry
	files uint64
}

const (
	maxCachedChildNameDirs    = 4096
	maxCachedChildNameEntries = 262144
	searchPrefixScanLimit     = 4096
)

// SizeTree preserves stable node IDs across incremental edits. Readers may run
// concurrently, but callers must serialize mutations with all readers.
type SizeTree struct {
	volume  VolumeID
	entries []treeSlot
	// Heap mode stores immutable pointer-free CSR edges; mapped mode reads CSR
	// directly from base. Only edited parents own separate child slices.
	childStart     []uint32
	childAt        []uint32
	childEdits     map[uint32][]uint32
	cacheMu        sync.Mutex
	childNames     map[uint32]map[string]uint32
	childNameCount int
	blocked        []string
	ntfs           bool
	// extraParents records hard-link parents that are not the selected FILE_NAME parent.
	// RecomputeAggregates must add them back; the selected parent alone under-counts.
	extraParents map[uint32][]uint32
	// Last measured volume totals when a display-only prune could not resolve links.
	prunedHardLinks *diskVolumeStats
	// base is the mapped v7 file a loaded index keeps instead of a second heap
	// copy. Nil for trees built in memory. Reads consult it; writes land in
	// overrides so the mapping stays shared and read-only.
	reboundFrom weak.Pointer[SizeTree]
	base        *mappedTreeBase
	baseCount   int
	overrides   map[uint32]treeSlot
	// ancestorGen counts ancestor walks. Walks use a stack-allocated [257]uint32
	// cycle buffer so no full-volume scratch array stays pinned on SizeTree.
	ancestorGen uint32
}

func saturatingAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}
func saturatingSub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}
func NewSizeTree(volume VolumeID, entries []TreeIndexEntry) *SizeTree {
	if len(entries) == 0 {
		entries = []TreeIndexEntry{{Name: volume.Label, IsDir: true, Used: true}}
	}
	slots := make([]treeSlot, len(entries))
	for i := range entries {
		slots[i].TreeIndexEntry = entries[i]
	}
	return newSizeTreeFromSlots(volume, slots)
}

// newSizeTreeFromSlots takes ownership of slots. The MFT build fills them
// directly; an intermediate []TreeIndexEntry was a second multi-million copy.
func newSizeTreeFromSlots(volume VolumeID, slots []treeSlot) *SizeTree {
	if len(slots) == 0 {
		slots = []treeSlot{{TreeIndexEntry: TreeIndexEntry{Name: volume.Label, IsDir: true, Used: true}}}
	}
	t := &SizeTree{volume: volume, childNames: make(map[uint32]map[string]uint32), entries: slots}
	t.RebuildChildArrays()
	t.RecomputeAggregates()
	return t
}

// heapEdge is the parent link a heap node contributes through: a used node
// under a different, used directory. Child arrays and aggregates share it.
func heapEdge(entries []treeSlot, i int) (uint32, bool) {
	e := &entries[i]
	p := e.Parent
	if i == 0 || !e.Used || p == uint32(i) || int(p) >= len(entries) || !entries[p].Used || !entries[p].IsDir {
		return 0, false
	}
	return p, true
}

// Clone owns independent mutable slots, edges and coverage metadata.
func (t *SizeTree) Clone() *SizeTree {
	out := &SizeTree{
		volume:          t.volume,
		entries:         append([]treeSlot(nil), t.entries...),
		childStart:      t.childStart,
		childAt:         t.childAt,
		childNames:      make(map[uint32]map[string]uint32),
		blocked:         append([]string(nil), t.blocked...),
		ntfs:            t.ntfs,
		extraParents:    cloneExtraParents(t.extraParents),
		prunedHardLinks: t.prunedHardLinks,
		base:            t.base,
		baseCount:       t.baseCount,
	}
	if len(t.overrides) > 0 {
		out.overrides = make(map[uint32]treeSlot, len(t.overrides))
		for idx, slot := range t.overrides {
			out.overrides[idx] = slot
		}
	}
	if len(t.childEdits) > 0 {
		out.childEdits = make(map[uint32][]uint32, len(t.childEdits))
		for parent, kids := range t.childEdits {
			out.childEdits[parent] = append([]uint32(nil), kids...)
		}
	}
	if t.base == nil && len(t.childStart) == 0 && len(t.entries) > 1 {
		out.RebuildChildArrays()
	}
	return out
}
func SizeTreeFromSnapshot(volume VolumeID, snapshot []TreeSnapshotEntry) *SizeTree {
	snapshot = append([]TreeSnapshotEntry(nil), snapshot...)
	sort.SliceStable(snapshot, func(i, j int) bool {
		return strings.Count(filepath.Clean(snapshot[i].Path), string(filepath.Separator)) < strings.Count(filepath.Clean(snapshot[j].Path), string(filepath.Separator))
	})
	entries := []TreeIndexEntry{{Name: volume.Label, IsDir: true, Used: true}}
	paths := map[string]uint32{filepath.Clean(volume.Mount): 0}
	for _, e := range snapshot {
		path := filepath.Clean(e.Path)
		if path == filepath.Clean(volume.Mount) || !pathWithin(path, volume.Mount) {
			continue
		}
		parent, ok := paths[filepath.Dir(path)]
		if !ok || !entries[parent].IsDir {
			continue
		}
		paths[path] = uint32(len(entries))
		entries = append(entries, TreeIndexEntry{Parent: parent, Name: filepath.Base(path), IsDir: e.IsDir, Size: e.Size, Mtime: e.Mtime, Used: true})
	}
	return NewSizeTree(volume, entries)
}
func (t *SizeTree) Volume() VolumeID { return t.volume }
func (t *SizeTree) Root() uint32     { return 0 }

// IsMappedReplacementOf identifies the exact heap snapshot reread after a save.
// A later edit can share the mapping but must not inherit its predecessor.
func (t *SizeTree) IsMappedReplacementOf(old *SizeTree) bool {
	return old != nil && t.IsMapped() && t.reboundFrom.Value() == old
}

func (t *SizeTree) IsMapped() bool { return t != nil && t.base != nil }
func (t *SizeTree) Valid(idx uint32) bool {
	return uint64(idx) < uint64(t.nodeCount()) && t.nodeFlags(idx)&cacheUsedBit != 0
}
func (t *SizeTree) IsDir(idx uint32) bool {
	const directory = cacheUsedBit | cacheDirBit
	return uint64(idx) < uint64(t.nodeCount()) && t.nodeFlags(idx)&directory == directory
}

// Flags on a validated mapped base do not require decoding or copying a name.
func (t *SizeTree) nodeFlags(idx uint32) uint32 {
	var e treeSlot
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			e = slot
		} else {
			return t.base.bits(idx)
		}
	} else {
		e = t.entries[int(idx)-t.baseCount]
	}
	var flags uint32
	if e.Used {
		flags |= cacheUsedBit
	}
	if e.IsDir {
		flags |= cacheDirBit
	}
	return flags
}

// nodeCount counts the mapped base plus nodes appended after it.
func (t *SizeTree) nodeCount() int {
	if t == nil {
		return 0
	}
	return t.baseCount + len(t.entries)
}

// slot reads one node. Mapped base nodes come from the shared file unless an
// override replaced them; appended nodes live in entries.
func (t *SizeTree) slot(idx uint32) treeSlot {
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			return slot
		}
		return t.base.slot(idx)
	}
	return t.entries[int(idx)-t.baseCount]
}

// slotValues reads serialization fields without copying a mapped name.
// Base names are absent: these values must never be written back with setSlot.
func (t *SizeTree) slotValues(idx uint32) treeSlot {
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			return slot
		}
		return t.base.values(idx)
	}
	return t.entries[int(idx)-t.baseCount]
}

// rawName reads a node's name without decoding mapped size/mtime/file counts.
func (t *SizeTree) rawName(idx uint32) string {
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			return slot.Name
		}
		return t.base.name(idx)
	}
	return t.entries[int(idx)-t.baseCount].Name
}

// matchNodeName tests a live node's name without allocating a string copy on
// mapped base nodes.
func (t *SizeTree) matchNodeName(idx uint32, matchBytes func([]byte) bool, matchStr func(string) bool) bool {
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			return matchStr(slot.Name)
		}
		return t.base.matchName(idx, matchBytes)
	}
	return matchStr(t.entries[int(idx)-t.baseCount].Name)
}

// setSlot writes one node. A mapped base node becomes an override so the shared
// file is never mutated; an appended node is written in place.
func (t *SizeTree) setSlot(idx uint32, slot treeSlot) {
	if int(idx) < t.baseCount {
		if t.overrides == nil {
			t.overrides = map[uint32]treeSlot{}
		}
		t.overrides[idx] = slot
		return
	}
	t.entries[int(idx)-t.baseCount] = slot
}
func (t *SizeTree) EntryName(idx uint32) string {
	if !t.Valid(idx) {
		return ""
	}
	return t.rawName(idx)
}
func (t *SizeTree) NameOf(idx uint32) string {
	if idx == 0 {
		return t.volume.Label
	}
	return t.EntryName(idx)
}
func (t *SizeTree) SizeOf(idx uint32) uint64 {
	if uint64(idx) >= uint64(t.nodeCount()) {
		return 0
	}
	e := t.slotValues(idx)
	if !e.Used {
		return 0
	}
	return e.Size
}
func (t *SizeTree) FileCountOf(idx uint32) uint64 {
	if uint64(idx) >= uint64(t.nodeCount()) {
		return 0
	}
	e := t.slotValues(idx)
	if !e.Used {
		return 0
	}
	if !e.IsDir {
		return 1
	}
	return e.files
}
func (t *SizeTree) ParentOf(idx uint32) (uint32, bool) {
	if idx == 0 || uint64(idx) >= uint64(t.nodeCount()) {
		return 0, false
	}
	e := t.slotValues(idx)
	if !e.Used {
		return 0, false
	}
	p := e.Parent
	return p, p != idx && t.Valid(p)
}
func (t *SizeTree) ChildIndices(idx uint32) []uint32 {
	if !t.Valid(idx) {
		return nil
	}
	return t.childList(idx).copy()
}
func (t *SizeTree) PathOf(idx uint32) string { return t.PathOfWith(idx, make(map[uint32]string)) }
func (t *SizeTree) PathOfWith(idx uint32, cache map[uint32]string) string {
	if !t.Valid(idx) {
		return ""
	}
	var chain []uint32
	cur := idx
	base := ""
	for depth := 0; depth <= 512; depth++ {
		if cur == 0 {
			base = t.volume.Mount
			break
		}
		if p, ok := cache[cur]; ok {
			base = p
			break
		}
		if uint64(cur) >= uint64(t.nodeCount()) {
			return ""
		}
		e := t.slotValues(cur)
		if !e.Used {
			return ""
		}
		chain = append(chain, cur)
		next := e.Parent
		if next == cur {
			return ""
		}
		cur = next
	}
	if base == "" {
		return ""
	}
	for i := len(chain) - 1; i >= 0; i-- {
		name := t.rawName(chain[i])
		// Never synthesize a deletion path from an untrusted index component.
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || filepath.IsAbs(name) {
			return ""
		}
		base = filepath.Join(base, name)
		cache[chain[i]] = base
	}
	return base
}
func (t *SizeTree) findChild(parent uint32, name string) (uint32, bool) {
	t.cacheMu.Lock()
	defer t.cacheMu.Unlock()
	if !t.IsDir(parent) {
		return 0, false
	}
	if t.childNames == nil {
		t.childNames = make(map[uint32]map[string]uint32)
	}
	m, ok := t.childNames[parent]
	if !ok {
		m = make(map[string]uint32)
		for c := range t.childList(parent).all {
			if t.Valid(c) {
				key := asciiLower(t.rawName(c))
				if _, found := m[key]; !found {
					m[key] = c
				}
			}
		}
		for len(t.childNames) >= maxCachedChildNameDirs || (t.childNameCount+len(m) > maxCachedChildNameEntries && len(t.childNames) > 0) {
			for k, old := range t.childNames {
				delete(t.childNames, k)
				t.childNameCount -= len(old)
				break
			}
		}
		t.childNames[parent] = m
		t.childNameCount += len(m)
	}
	key := asciiLower(name)
	idx, ok := m[key]
	if !ok {
		return 0, false
	}
	if t.Valid(idx) {
		return idx, true
	}
	for c := range t.childList(parent).all {
		if t.Valid(c) && asciiLower(t.rawName(c)) == key {
			m[key] = c
			return c, true
		}
	}
	delete(m, key)
	t.childNameCount--
	return 0, false
}
func isCleanUnixAbsPath(p string) bool {
	if filepath.Separator != '/' || len(p) == 0 || p[0] != '/' {
		return false
	}
	if len(p) == 1 {
		return true
	}
	if p[len(p)-1] == '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] != '/' {
			continue
		}
		if i+1 < len(p) {
			next := p[i+1]
			if next == '/' {
				return false
			}
			if next == '.' {
				if i+2 == len(p) || p[i+2] == '/' {
					return false
				}
				if p[i+2] == '.' && (i+3 == len(p) || p[i+3] == '/') {
					return false
				}
			}
		}
	}
	return true
}

func isCleanWindowsDrivePath(p string) bool {
	if len(p) < 3 || p[1] != ':' || p[2] != '\\' {
		return false
	}
	d := p[0]
	if !((d >= 'A' && d <= 'Z') || (d >= 'a' && d <= 'z')) {
		return false
	}
	if len(p) == 3 {
		return true
	}
	if p[len(p)-1] == '\\' {
		return false
	}
	for i := 2; i < len(p); i++ {
		c := p[i]
		if c == '/' {
			return false
		}
		if c != '\\' {
			continue
		}
		if i+1 < len(p) {
			next := p[i+1]
			if next == '\\' {
				return false
			}
			if next == '.' {
				if i+2 == len(p) || p[i+2] == '\\' {
					return false
				}
				if p[i+2] == '.' && (i+3 == len(p) || p[i+3] == '\\') {
					return false
				}
			}
		}
	}
	return true
}

func asciiEqualFoldBytes(a, b string) bool {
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

func relWithinWindowsDriveMount(mount, path string) (string, bool, bool) {
	if !isCleanWindowsDrivePath(mount) || !isCleanWindowsDrivePath(path) {
		return "", false, false
	}
	if len(path) < len(mount) || !asciiEqualFoldBytes(path[:len(mount)], mount) {
		// Non-ASCII case differences fall back to filepath.Rel.
		for i := 0; i < len(mount) && i < len(path); i++ {
			if mount[i] >= 0x80 || path[i] >= 0x80 {
				return "", false, false
			}
		}
		return "", false, true
	}
	if len(mount) == 3 {
		if len(path) == 3 {
			return ".", true, true
		}
		return path[3:], true, true
	}
	if len(path) == len(mount) {
		return ".", true, true
	}
	if path[len(mount)] == '\\' {
		return path[len(mount)+1:], true, true
	}
	return "", false, true
}

// relWithinMount returns path relative to mount when path is inside mount.
// Clean Unix and Windows drive absolute paths bypass filepath.Rel/Clean to
// avoid per-lookup allocations on hot incremental refresh paths.
func relWithinMount(mount, path string) (string, bool) {
	if filepath.Separator == '\\' {
		if rel, ok, handled := relWithinWindowsDriveMount(mount, path); handled {
			return rel, ok
		}
	}
	if isCleanUnixAbsPath(mount) && isCleanUnixAbsPath(path) {
		if mount == "/" {
			if path == "/" {
				return ".", true
			}
			return path[1:], true
		}
		if len(path) >= len(mount) && path[:len(mount)] == mount {
			if len(path) == len(mount) {
				return ".", true
			}
			if path[len(mount)] == '/' {
				return path[len(mount)+1:], true
			}
		}
		return "", false
	}
	rel, err := filepath.Rel(mount, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

func (t *SizeTree) FindPath(path string) []uint32 {
	if !t.Valid(0) {
		return nil
	}
	rel, ok := relWithinMount(t.volume.Mount, path)
	if !ok {
		return nil
	}
	chain := []uint32{0}
	if rel == "." {
		return chain
	}
	cur := uint32(0)
	for len(rel) > 0 {
		var comp string
		if i := strings.IndexByte(rel, filepath.Separator); i >= 0 {
			comp, rel = rel[:i], rel[i+1:]
		} else {
			comp, rel = rel, ""
		}
		idx, found := t.findChild(cur, comp)
		if !found {
			break
		}
		chain = append(chain, idx)
		cur = idx
	}
	return chain
}
func (t *SizeTree) FindNodeByPath(path string) (uint32, bool) {
	if !t.Valid(0) {
		return 0, false
	}
	rel, ok := relWithinMount(t.volume.Mount, path)
	if !ok {
		return 0, false
	}
	if rel == "." {
		return 0, true
	}
	cur := uint32(0)
	for len(rel) > 0 {
		var comp string
		if i := strings.IndexByte(rel, filepath.Separator); i >= 0 {
			comp, rel = rel[:i], rel[i+1:]
		} else {
			comp, rel = rel, ""
		}
		idx, found := t.findChild(cur, comp)
		if !found {
			return 0, false
		}
		cur = idx
	}
	return cur, true
}
func (t *SizeTree) ownSize(idx uint32) uint64 {
	if !t.IsDir(idx) {
		return t.SizeOf(idx)
	}
	var size uint64
	for c := range t.childList(idx).all {
		if t.Valid(c) && !t.IsDir(c) {
			size = saturatingAdd(size, t.SizeOf(c))
		}
	}
	return size
}
func (t *SizeTree) node(idx uint32) Node {
	return Node{idx, t.NameOf(idx), t.IsDir(idx), t.SizeOf(idx), t.FileCountOf(idx), t.ownSize(idx)}
}

func (t *SizeTree) hiddenNTFSMetadata(idx uint32) bool {
	if !t.ntfs || !t.Valid(idx) {
		return false
	}
	// Do not key metadata visibility on slot index < 16: v7 compaction drops
	// unused MFT slots and renumbers ordinary $-prefixed directories like $user
	// into low slots. Rely on metadata names instead.
	return t.matchNodeName(idx, func(name []byte) bool {
		return (len(name) == 1 && name[0] == '.') || isNTFSMetaNameBytes(name)
	}, func(name string) bool {
		return name == "." || IsNTFSMetaName(name)
	})
}

func (t *SizeTree) isNTFSMetaNameNode(idx uint32) bool {
	return t.matchNodeName(idx, isNTFSMetaNameBytes, IsNTFSMetaName)
}

func (t *SizeTree) isDeclutterIgnoredDir(idx uint32) bool {
	return t.matchNodeName(idx, isDeclutterIgnoredDirNameBytes, IsDeclutterIgnoredDirName)
}

func (t *SizeTree) Children(idx uint32) []Node {
	var out []Node
	for _, c := range t.ChildIndices(idx) {
		if t.Valid(c) && !t.hiddenNTFSMetadata(c) {
			out = append(out, t.node(c))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Size != out[j].Size {
			return out[i].Size > out[j].Size
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func visitedContains(visited []uint32, idx uint32) bool {
	for _, v := range visited {
		if v == idx {
			return true
		}
	}
	return false
}

func (t *SizeTree) ancestors(idx uint32, fn func(*treeSlot)) {
	if t.nodeCount() == 0 {
		return
	}
	t.ancestorGen++
	// 256 matches the MFT parent walk. A fixed stack buffer stops cycles without
	// pinning a full-volume scratch slice on SizeTree.
	var visited [257]uint32
	visitedN := 0
	// Unmapped nodes are the MFT build. Copying the slot per file dominated it.
	// fn must not grow t.entries; the pointer would then address a stale array.
	if t.baseCount == 0 {
		entries := t.entries
		for depth := 0; depth <= 256 && int(idx) < len(entries) && entries[idx].Used; depth++ {
			if visitedContains(visited[:visitedN], idx) {
				return
			}
			visited[visitedN] = idx
			visitedN++
			fn(&entries[idx])
			if idx == 0 {
				return
			}
			next := entries[idx].Parent
			if next == idx {
				return
			}
			idx = next
		}
		return
	}
	for depth := 0; depth <= 256 && t.Valid(idx); depth++ {
		if visitedContains(visited[:visitedN], idx) {
			return
		}
		visited[visitedN] = idx
		visitedN++
		slot := t.slot(idx)
		fn(&slot)
		t.setSlot(idx, slot)
		if idx == 0 {
			return
		}
		next := slot.Parent
		if next == idx {
			return
		}
		idx = next
	}
}
func cloneExtraParents(in map[uint32][]uint32) map[uint32][]uint32 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[uint32][]uint32, len(in))
	for k, v := range in {
		out[k] = append([]uint32(nil), v...)
	}
	return out
}

func (t *SizeTree) NoteExtraParent(file, parent uint32) {
	if t == nil || !t.Valid(file) || !t.Valid(parent) {
		return
	}
	f := t.slotValues(file)
	if f.Parent == parent || f.IsDir {
		return
	}
	if t.extraParents == nil {
		t.extraParents = map[uint32][]uint32{}
	}
	for _, existing := range t.extraParents[file] {
		if existing == parent {
			return
		}
	}
	t.extraParents[file] = append(t.extraParents[file], parent)
}

func (t *SizeTree) RecomputeAggregates() {
	if t.baseCount == 0 {
		t.recomputeHeapAggregates()
		return
	}
	for i := 0; i < t.nodeCount(); i++ {
		idx := uint32(i)
		if t.nodeFlags(idx)&cacheDirBit != 0 {
			slot := t.slot(idx)
			slot.Size = 0
			slot.files = 0
			t.setSlot(idx, slot)
		}
	}
	for i := 0; i < t.nodeCount(); i++ {
		e := t.slotValues(uint32(i))
		if !e.Used || e.IsDir {
			continue
		}
		t.ancestors(e.Parent, func(p *treeSlot) { p.Size = saturatingAdd(p.Size, e.Size); p.files = saturatingAdd(p.files, 1) })
		for _, parent := range t.extraParents[uint32(i)] {
			if parent == e.Parent || !t.Valid(parent) {
				continue
			}
			t.ancestors(parent, func(p *treeSlot) { p.Size = saturatingAdd(p.Size, e.Size); p.files = saturatingAdd(p.files, 1) })
		}
	}
}

// recomputeHeapAggregates rolls file sizes up in place. A closure per file
// allocated millions of times on an MFT tree; Rust updates the arrays directly.
//
// Each edge is visited once: files add to their directory, and a directory
// adds its total to its parent after all of its child directories have. A
// per-file ancestor walk was O(files × depth) and most of the MFT tree build.
// Directories in a cycle never drain, so a cycle stays local instead of
// reaching the root. Extra hard-link parents still walk their ancestors.
func (t *SizeTree) recomputeHeapAggregates() {
	entries := t.entries
	for i := range entries {
		if entries[i].IsDir {
			entries[i].Size = 0
			entries[i].files = 0
		}
	}
	n := len(entries)
	pending := make([]uint32, n)
	for i := range entries {
		p, ok := heapEdge(entries, i)
		if !ok {
			continue
		}
		if entries[i].IsDir {
			pending[p]++
		} else {
			entries[p].Size = saturatingAdd(entries[p].Size, entries[i].Size)
			entries[p].files = saturatingAdd(entries[p].files, 1)
		}
	}
	var ready []uint32
	for i := range entries {
		if entries[i].Used && entries[i].IsDir && pending[i] == 0 {
			ready = append(ready, uint32(i))
		}
	}
	for len(ready) > 0 {
		d := ready[len(ready)-1]
		ready = ready[:len(ready)-1]
		p, ok := heapEdge(entries, int(d))
		if !ok {
			continue
		}
		entries[p].Size = saturatingAdd(entries[p].Size, entries[d].Size)
		entries[p].files = saturatingAdd(entries[p].files, entries[d].files)
		if pending[p]--; pending[p] == 0 {
			ready = append(ready, p)
		}
	}
	if len(t.extraParents) == 0 {
		return
	}
	for i := range entries {
		e := &entries[i]
		if !e.Used || e.IsDir {
			continue
		}
		for _, parent := range t.extraParents[uint32(i)] {
			if parent == e.Parent || int(parent) >= n || !entries[parent].Used {
				continue
			}
			t.addHeapAncestors(entries, parent, e.Size)
		}
	}
}

func (t *SizeTree) addHeapAncestors(entries []treeSlot, idx uint32, size uint64) {
	t.ancestorGen++
	var visited [257]uint32
	visitedN := 0
	for depth := 0; depth <= 256 && int(idx) < len(entries) && entries[idx].Used; depth++ {
		if visitedContains(visited[:visitedN], idx) {
			return
		}
		visited[visitedN] = idx
		visitedN++
		entries[idx].Size = saturatingAdd(entries[idx].Size, size)
		entries[idx].files = saturatingAdd(entries[idx].files, 1)
		if idx == 0 {
			return
		}
		next := entries[idx].Parent
		if next == idx {
			return
		}
		idx = next
	}
}
func (t *SizeTree) SetDirTotals(idx uint32, size, files uint64) {
	if !t.IsDir(idx) {
		return
	}
	oldSize, oldFiles := t.SizeOf(idx), t.FileCountOf(idx)
	slot := t.slot(idx)
	slot.Size = size
	slot.files = files
	t.setSlot(idx, slot)
	if idx != 0 {
		t.ancestors(slot.Parent, func(e *treeSlot) {
			e.Size = saturatingAdd(saturatingSub(e.Size, oldSize), size)
			e.files = saturatingAdd(saturatingSub(e.files, oldFiles), files)
		})
	}
}
func (t *SizeTree) RemoveSubtree(idx uint32, size, files uint64) {
	if !t.Valid(idx) {
		return
	}
	parent := t.slotValues(idx).Parent
	stack := []uint32{idx}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !t.Valid(cur) {
			continue
		}
		for child := range t.childList(cur).all {
			stack = append(stack, child)
		}
		slot := t.slot(cur)
		if !slot.IsDir && len(t.extraParents) > 0 {
			if extras := t.extraParents[cur]; len(extras) > 0 {
				fileSize := slot.Size
				for _, ep := range extras {
					if ep != slot.Parent && t.Valid(ep) {
						t.ancestors(ep, func(e *treeSlot) {
							e.Size = saturatingSub(e.Size, fileSize)
							e.files = saturatingSub(e.files, 1)
						})
					}
				}
				delete(t.extraParents, cur)
			}
		}
		slot.Used = false
		t.setSlot(cur, slot)
		if old, ok := t.childNames[cur]; ok {
			delete(t.childNames, cur)
			t.childNameCount -= len(old)
		}
	}
	if idx != 0 {
		t.ancestors(parent, func(e *treeSlot) { e.Size = saturatingSub(e.Size, size); e.files = saturatingSub(e.files, files) })
	}
}
func (t *SizeTree) RemoveSubtreeInplace(idx uint32) {
	t.RemoveSubtree(idx, t.SizeOf(idx), t.FileCountOf(idx))
}

// Child edges stay either in heap CSR/edit storage or in the validated
// little-endian mapped CSR. The view never copies edges just to iterate them.
type treeChildView struct {
	slots []uint32
	data  []byte
	owner *mappedDiskIndex
}

func (v treeChildView) len() int {
	if v.data != nil {
		return len(v.data) / 4
	}
	return len(v.slots)
}
func (v treeChildView) at(i int) uint32 {
	if v.data != nil {
		child := cacheU32(v.data, i*4)
		runtime.KeepAlive(v.owner)
		return child
	}
	return v.slots[i]
}
func (v treeChildView) all(yield func(uint32) bool) {
	for i := 0; i < v.len(); i++ {
		if !yield(v.at(i)) {
			return
		}
	}
}
func (v treeChildView) copy() []uint32 {
	if v.len() == 0 {
		return nil
	}
	out := make([]uint32, v.len())
	for i := range out {
		out[i] = v.at(i)
	}
	return out
}
func (t *SizeTree) childList(parent uint32) treeChildView {
	if kids, ok := t.childEdits[parent]; ok {
		return treeChildView{slots: kids}
	}
	if t.base != nil {
		if int(parent) < t.baseCount {
			return t.base.children(parent)
		}
		return treeChildView{}
	}
	if int(parent)+1 < len(t.childStart) {
		start, stop := t.childStart[parent], t.childStart[parent+1]
		if start < stop {
			return treeChildView{slots: t.childAt[start:stop]}
		}
	}
	return treeChildView{}
}
func (t *SizeTree) link(parent, idx uint32) {
	if t.childEdits == nil {
		t.childEdits = make(map[uint32][]uint32)
	}
	kids, owned := t.childEdits[parent]
	if !owned {
		kids = t.childList(parent).copy()
	}
	t.childEdits[parent] = append(kids, idx)
	if m, ok := t.childNames[parent]; ok {
		key := asciiLower(t.rawName(idx))
		if _, found := m[key]; !found {
			m[key] = idx
			t.childNameCount++
		}
	}
}
func (t *SizeTree) UpsertFile(path string, size uint64) bool {
	return t.UpsertFileWithMtime(path, size, 0)
}
func (t *SizeTree) UpsertFileWithMtime(path string, size, mtime uint64) bool {
	parent, ok := t.FindNodeByPath(filepath.Dir(path))
	if !ok || !t.IsDir(parent) {
		return false
	}
	return t.upsertFileUnderParent(parent, filepath.Base(path), size, mtime)
}

func (t *SizeTree) upsertFileUnderParent(parent uint32, name string, size, mtime uint64) bool {
	if !t.IsDir(parent) || name == "." || name == string(filepath.Separator) || name == "" {
		return false
	}
	if idx, found := t.findChild(parent, name); found {
		if !t.IsDir(idx) && t.matchNodeName(idx, func(b []byte) bool { return string(b) == name }, func(s string) bool { return s == name }) {
			cur := t.slotValues(idx)
			if cur.Size == size && cur.Mtime == mtime {
				return true
			}
			old := cur.Size
			slot := t.slot(idx)
			slot.Size = size
			slot.Mtime = mtime
			t.setSlot(idx, slot)
			if old != size {
				t.ancestors(parent, func(e *treeSlot) { e.Size = saturatingAdd(saturatingSub(e.Size, old), size) })
				for _, ep := range t.extraParents[idx] {
					if ep != parent && t.Valid(ep) {
						t.ancestors(ep, func(e *treeSlot) { e.Size = saturatingAdd(saturatingSub(e.Size, old), size) })
					}
				}
			}
			return true
		}
		t.RemoveSubtreeInplace(idx)
	}
	idx := uint32(t.nodeCount())
	t.entries = append(t.entries, treeSlot{TreeIndexEntry: TreeIndexEntry{Parent: parent, Name: name, IsDir: false, Size: size, Used: true, Mtime: mtime}})
	t.link(parent, idx)
	t.ancestors(parent, func(e *treeSlot) { e.Size = saturatingAdd(e.Size, size); e.files = saturatingAdd(e.files, 1) })
	return true
}
func (t *SizeTree) AppendSubtree(parent uint32, subtree *SizeTree, rootName string) {
	if !t.IsDir(parent) || subtree == nil || !subtree.Valid(0) || subtree == t {
		return
	}
	mapping := make(map[uint32]uint32)
	// Keep slot order: capped nonempty searches depend on it. Map before
	// copying so acquisition indexes may contain parents after their children.
	base := t.nodeCount()
	next := uint32(base)
	for old := 0; old < subtree.nodeCount(); old++ {
		if subtree.Valid(uint32(old)) {
			mapping[uint32(old)] = next
			next++
		}
	}
	for old := 0; old < subtree.nodeCount(); old++ {
		if !subtree.Valid(uint32(old)) {
			continue
		}
		e := subtree.slot(uint32(old))
		p := parent
		if old == 0 {
			e.Name = rootName
		} else {
			var ok bool
			p, ok = mapping[e.Parent]
			if !ok {
				e.Used = false
				p = parent
			}
		}
		e.Parent = p
		t.entries = append(t.entries, e)
	}
	for i := base; i < t.nodeCount(); i++ {
		e := t.slotValues(uint32(i))
		if e.Used && t.IsDir(e.Parent) {
			t.link(e.Parent, uint32(i))
		}
	}
	t.ancestors(parent, func(e *treeSlot) {
		e.Size = saturatingAdd(e.Size, subtree.SizeOf(0))
		e.files = saturatingAdd(e.files, subtree.FileCountOf(0))
	})
	t.appendSubtreeCoverage(parent, rootName, subtree.volume, subtree.blocked)
}

func (t *SizeTree) appendSubtreeCoverage(parent uint32, rootName string, volume VolumeID, gaps []string) {
	newRoot := filepath.Join(t.PathOf(parent), rootName)
	for _, blocked := range gaps {
		if pathWithin(blocked, volume.Mount) {
			rel, _ := filepath.Rel(volume.Mount, blocked)
			t.blocked = append(t.blocked, filepath.Join(newRoot, rel))
		}
	}
}
func (t *SizeTree) RebuildChildArrays() {
	t.childNames = make(map[uint32]map[string]uint32)
	t.childNameCount = 0
	if t.base != nil {
		// Base identities do not move. Rebuild only appended edges; tombstones
		// in shared lists are filtered by readers, as with RemoveSubtree.
		t.childEdits = make(map[uint32][]uint32)
		for i, e := range t.entries {
			idx := uint32(t.baseCount + i)
			if e.Used && e.Parent != idx && t.IsDir(e.Parent) {
				t.link(e.Parent, idx)
			}
		}
		return
	}
	t.childEdits = nil
	n := len(t.entries)
	counts := make([]uint32, n)
	var total uint32
	for i := 1; i < n; i++ {
		if p, ok := heapEdge(t.entries, i); ok {
			counts[p]++
			total++
		}
	}
	start := make([]uint32, n+1)
	var cursor uint32
	for i, c := range counts {
		start[i] = cursor
		cursor += c
	}
	start[n] = cursor
	at := make([]uint32, total)
	copy(counts, start[:n])
	for i := 1; i < n; i++ {
		if p, ok := heapEdge(t.entries, i); ok {
			at[counts[p]] = uint32(i)
			counts[p]++
		}
	}
	t.childStart = start
	t.childAt = at
}
func (t *SizeTree) CountUsedDirs() uint64 {
	return t.countUsed(true)
}
func (t *SizeTree) CountUsedFiles() uint64 {
	return t.countUsed(false)
}

// UniqueFileSize returns the deduplicated sum of all live file slots (counting
// each hard-linked MFT file record once, unlike root SizeOf(0) which includes
// extra hard-link parent totals).
func (t *SizeTree) UniqueFileSize() uint64 {
	if t.prunedHardLinks != nil {
		return t.prunedHardLinks.UniqueSize
	}
	if t.base != nil {
		baseTotal := t.base.uniqueFileSize()
		var added, removed uint64
		for idx, e := range t.overrides {
			if t.base.bits(idx)&(cacheUsedBit|cacheDirBit) == cacheUsedBit {
				removed = saturatingAdd(removed, t.base.values(idx).Size)
			}
			if e.Used && !e.IsDir {
				added = saturatingAdd(added, e.Size)
			}
		}
		for _, e := range t.entries {
			if e.Used && !e.IsDir {
				added = saturatingAdd(added, e.Size)
			}
		}
		if removed >= added {
			return saturatingSub(baseTotal, removed-added)
		}
		return saturatingAdd(baseTotal, added-removed)
	}
	if len(t.extraParents) == 0 {
		rootFiles := t.FileCountOf(0)
		if rootFiles < math.MaxUint32 && rootFiles == t.CountUsedFiles() {
			return t.SizeOf(0)
		}
	}
	var total uint64
	for _, e := range t.entries {
		if e.Used && !e.IsDir {
			total = saturatingAdd(total, e.Size)
		}
	}
	return total
}

// volumeStats includes the last measured volume totals after a display-only
// prune whose changes to NTFS hard-link accounting could not be resolved.
func (t *SizeTree) volumeStats() diskVolumeStats {
	if t.prunedHardLinks != nil {
		return *t.prunedHardLinks
	}
	return diskVolumeStats{
		TotalSize: t.SizeOf(0), FileCount: t.FileCountOf(0),
		UniqueSize: t.UniqueFileSize(), UniqueFiles: t.CountUsedFiles(),
	}
}

type diskVolumeStats struct {
	TotalSize, FileCount, UniqueSize, UniqueFiles uint64
}

func (t *SizeTree) countUsed(directory bool) uint64 {
	var n uint64
	if t.base != nil {
		// The immutable base's counts were checked against every record at
		// load. Only overlays can change them; root aggregates are different.
		n = t.base.usedCount(directory)
		want := uint32(cacheUsedBit)
		if directory {
			want |= cacheDirBit
		}
		for idx, e := range t.overrides {
			if t.base.bits(idx)&(cacheUsedBit|cacheDirBit) == want {
				n--
			}
			if e.Used && e.IsDir == directory {
				n++
			}
		}
	}
	for _, e := range t.entries {
		if e.Used && e.IsDir == directory {
			n++
		}
	}
	return n
}
func (t *SizeTree) CompactEntries() []TreeIndexEntry {
	var out []TreeIndexEntry
	mapping := make(map[uint32]uint32)
	var next uint32
	for idx := 0; idx < t.nodeCount(); idx++ {
		if t.Valid(uint32(idx)) {
			mapping[uint32(idx)] = next
			next++
		}
	}
	for idx := 0; idx < t.nodeCount(); idx++ {
		if !t.Valid(uint32(idx)) {
			continue
		}
		slot := t.slot(uint32(idx))
		e := slot.TreeIndexEntry
		if idx != 0 {
			parent, ok := mapping[e.Parent]
			if ok {
				e.Parent = parent
			} else {
				e.Parent = math.MaxUint32
			}
		}
		if e.IsDir {
			e.Size = 0
		}
		out = append(out, e)
	}
	return out
}

// Blocked subtrees (including dataless cloud directories) are not covered by
// cached aggregates. Missing nodes are unknown, never evidence of absence.
func (t *SizeTree) SetBlockedSubtrees(paths []string) { t.blocked = append([]string(nil), paths...) }
func (t *SizeTree) BlockedSubtrees() []string         { return append([]string(nil), t.blocked...) }
func (t *SizeTree) CoversSubtree(path string) bool {
	if _, ok := t.FindNodeByPath(path); !ok {
		return false
	}
	for _, blocked := range t.blocked {
		if pathWithin(asciiLower(path), asciiLower(blocked)) || pathWithin(asciiLower(blocked), asciiLower(path)) {
			return false
		}
	}
	return true
}

type SubtreeFile struct {
	Idx         uint32
	Size, Mtime uint64
}

func (t *SizeTree) CollectSubtreeFiles(root uint32, maxDepth int, minSize, maxSize uint64) []SubtreeFile {
	type item struct {
		idx   uint32
		depth int
	}
	stack := []item{{root, 0}}
	var out []SubtreeFile
	seen := make(map[uint32]bool)
	n := uint64(t.nodeCount())
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !t.Valid(cur.idx) || seen[cur.idx] {
			continue
		}
		seen[cur.idx] = true
		for c := range t.childList(cur.idx).all {
			if uint64(c) >= n {
				continue
			}
			e := t.slotValues(c)
			if !e.Used {
				continue
			}
			if e.IsDir {
				if cur.depth < maxDepth && !t.isDeclutterIgnoredDir(c) {
					stack = append(stack, item{c, cur.depth + 1})
				}
			} else if e.Size >= minSize && e.Size <= maxSize {
				out = append(out, SubtreeFile{c, e.Size, e.Mtime})
			}
		}
	}
	return out
}

type sizedNode struct {
	size uint64
	idx  uint32
}
type sizeHeap []sizedNode

func (h sizeHeap) Len() int { return len(h) }
func (h sizeHeap) Less(i, j int) bool {
	if h[i].size != h[j].size {
		return h[i].size < h[j].size
	}
	return h[i].idx < h[j].idx
}
func (h sizeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *sizeHeap) Push(x any)   { *h = append(*h, x.(sizedNode)) }
func (h *sizeHeap) Pop() any     { a := *h; x := a[len(a)-1]; *h = a[:len(a)-1]; return x }

func (h *sizeHeap) push(x sizedNode) {
	s := append(*h, x)
	i := len(s) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !s.Less(i, p) {
			break
		}
		s[p], s[i] = s[i], s[p]
		i = p
	}
	*h = s
}

func (h sizeHeap) siftDown(i int) {
	n := len(h)
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && h.Less(right, left) {
			smallest = right
		}
		if !h.Less(smallest, i) {
			break
		}
		h[i], h[smallest] = h[smallest], h[i]
		i = smallest
	}
}

func normToNativePath(n string) string {
	s := strings.ReplaceAll(n, `\`, "/")
	if s == "" {
		return string(filepath.Separator)
	}
	if len(s) >= 2 && s[1] == ':' {
		return filepath.FromSlash(s)
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return filepath.FromSlash(s)
}

// largestFileHiddenDirs is the subtree-hidden set for the large-files list:
// prefix-protected directories and whitelist roots, not exact-protected folders
// like Desktop. The heap walks parent indexes; it must not PathOf or IsProtected.
var (
	macNativeHiddenPrefixes = []string{
		"/system", "/library", "/applications", "/bin", "/sbin", "/usr",
		"/private/etc", "/private/var/db", "/private/var/root", "/private/var/vm", "/private/var/protected",
	}
	macNativeMountedRoles = []string{
		"/Volumes/recovery", "/Volumes/preboot", "/Volumes/update", "/Volumes/vm",
	}
)

func macPathUnderMount(path, mount string) bool {
	if mount == "/" {
		return true
	}
	if len(path) < len(mount) {
		return false
	}
	for i := 0; i < len(mount); i++ {
		a, b := path[i], mount[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return len(path) == len(mount) || path[len(mount)] == '/'
}

func (t *SizeTree) largestFileHiddenDirs() map[uint32]bool {
	dirs := map[uint32]bool{}
	mark := func(path string) {
		if idx, ok := t.FindNodeByPath(path); ok {
			dirs[idx] = true
		}
	}
	if runtime.GOOS == "darwin" {
		// Pre-built native paths avoid per-call string allocations and skip
		// root-only prefixes on volumes mounted outside them.
		mount := t.volume.Mount
		for _, path := range macNativeHiddenPrefixes {
			if macPathUnderMount(path, mount) {
				mark(path)
			}
		}
		for _, path := range macNativeMountedRoles {
			if macPathUnderMount(path, mount) {
				mark(path)
			}
		}
	}
	if runtime.GOOS == "windows" {
		if winRaw := strings.TrimRight(windowsDir(), `\/`); winRaw != "" {
			win := normToNativePath(winRaw)
			if winIdx, ok := t.FindNodeByPath(win); ok {
				for _, sub := range []string{"System32", "SysWOW64", "WinSxS", "Boot", "Fonts", "Servicing", "Installer", "SoftwareDistribution"} {
					if idx, ok := t.findChild(winIdx, sub); ok {
						dirs[idx] = true
					}
				}
			} else if pathWithin(t.volume.Mount, win) {
				for _, sub := range []string{"System32", "SysWOW64", "WinSxS", "Boot", "Fonts", "Servicing", "Installer", "SoftwareDistribution"} {
					mark(filepath.Join(win, sub))
				}
			}
		}
		for _, name := range []string{"Program Files", "Program Files (x86)", "System Volume Information", "$Windows.~BT", "Recovery"} {
			if idx, ok := t.findChild(0, name); ok {
				dirs[idx] = true
			}
		}
	}
	for _, path := range whitelistPaths() {
		mark(path)
	}
	return dirs
}

func (t *SizeTree) underHiddenLargestDir(idx uint32, dirs map[uint32]bool) bool {
	if len(dirs) == 0 {
		return false
	}
	n := uint64(t.nodeCount())
	for depth := 0; depth <= 256 && uint64(idx) < n; depth++ {
		e := t.slotValues(idx)
		if !e.Used {
			return false
		}
		if dirs[idx] {
			return true
		}
		if idx == 0 {
			return false
		}
		next := e.Parent
		if next == idx {
			return false
		}
		idx = next
	}
	return false
}

func (t *SizeTree) topNodes(ctx context.Context, n int, filesOnly bool) []sizedNode {
	if n <= 0 {
		return nil
	}
	total := t.nodeCount()
	h := make(sizeHeap, 0, min(n, total))
	var hidden map[uint32]bool
	if filesOnly {
		hidden = t.largestFileHiddenDirs()
	}
	for i := 0; i < total; i++ {
		if i%4096 == 0 && ctx.Err() != nil {
			return nil
		}
		idx := uint32(i)
		e := t.slotValues(idx)
		if !e.Used || (filesOnly && (e.IsDir || e.Size == 0)) {
			continue
		}
		if len(h) == n && e.Size <= h[0].size {
			continue
		}
		if t.hiddenNTFSMetadata(idx) {
			continue
		}
		if filesOnly && (t.isNTFSMetaNameNode(idx) || t.underHiddenLargestDir(idx, hidden)) {
			continue
		}
		if len(h) < n {
			h.push(sizedNode{e.Size, idx})
		} else {
			h[0] = sizedNode{e.Size, idx}
			h.siftDown(0)
		}
	}
	sort.Slice(h, func(i, j int) bool {
		if h[i].size != h[j].size {
			return h[i].size > h[j].size
		}
		return h[i].idx < h[j].idx
	})
	return h
}
func (t *SizeTree) LargestFiles(n int) []Node {
	var out []Node
	for _, e := range t.topNodes(context.Background(), n, true) {
		out = append(out, t.node(e.idx))
	}
	return out
}
func (t *SizeTree) Search(query string, maxResults int) []SearchHit {
	return t.SearchCancellable(context.Background(), query, maxResults)
}

// SearchCancellable returns nil on cancellation. Nonempty searches select the
// first N matching slots, then sort them by size, matching the original contract.
func (t *SizeTree) SearchCancellable(ctx context.Context, query string, maxResults int) []SearchHit {
	if maxResults <= 0 || ctx.Err() != nil {
		return nil
	}
	p := ParseNamePattern(query)
	var candidates []sizedNode
	if p.Empty() {
		candidates = t.topNodes(ctx, maxResults, false)
	} else {
		var ok bool
		candidates, ok = t.searchMatchingNodes(ctx, p, maxResults)
		if !ok {
			return nil
		}
		sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].size > candidates[j].size })
	}
	var out []SearchHit
	cache := make(map[uint32]string)
	for _, c := range candidates {
		e := t.slot(c.idx)
		path := t.PathOfWith(c.idx, cache)
		if path != "" {
			out = append(out, SearchHit{path, e.Name, e.IsDir, e.Size, e.Mtime})
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}

func (t *SizeTree) searchMatchingNodes(ctx context.Context, p NamePattern, maxResults int) ([]sizedNode, bool) {
	var candidates []sizedNode
	if t.base == nil {
		entries := t.entries
		for i := range entries {
			if i%4096 == 0 && ctx.Err() != nil {
				return nil, false
			}
			e := &entries[i]
			if e.Used && !t.hiddenNTFSMetadata(uint32(i)) && p.MatchesRaw(e.Name) {
				candidates = append(candidates, sizedNode{e.Size, uint32(i)})
				if len(candidates) >= maxResults {
					break
				}
			}
		}
		return candidates, true
	}
	matchBytes := func(name []byte) bool { return patternMatchesBytes(p, name) }
	matchStr := p.MatchesRaw
	checkBaseNode := func(idx uint32) bool {
		if ov, ok := t.overrides[idx]; ok {
			if ov.Used && !t.hiddenNTFSMetadata(idx) && matchStr(ov.Name) {
				candidates = append(candidates, sizedNode{ov.Size, idx})
				return len(candidates) >= maxResults
			}
			return false
		}
		if t.base.bits(idx)&cacheUsedBit == 0 {
			return false
		}
		if t.base.matchName(idx, matchBytes) && !t.hiddenNTFSMetadata(idx) {
			candidates = append(candidates, sizedNode{t.base.values(idx).Size, idx})
			return len(candidates) >= maxResults
		}
		return false
	}
	prefixEnd := min(t.baseCount, searchPrefixScanLimit)
	full := false
	for i := 0; i < prefixEnd; i++ {
		if i%4096 == 0 && ctx.Err() != nil {
			return nil, false
		}
		if checkBaseNode(uint32(i)) {
			full = true
			break
		}
	}
	if !full && prefixEnd < t.baseCount {
		if ctx.Err() != nil {
			return nil, false
		}
		matchedOffs := t.base.matchingNameOffsets(matchBytes)
		if ctx.Err() != nil {
			return nil, false
		}
		if len(matchedOffs) == 0 {
			if len(t.overrides) > 0 {
				var ovKeys []uint32
				for idx := range t.overrides {
					if int(idx) >= prefixEnd && int(idx) < t.baseCount {
						ovKeys = append(ovKeys, idx)
					}
				}
				sort.Slice(ovKeys, func(i, j int) bool { return ovKeys[i] < ovKeys[j] })
				for _, idx := range ovKeys {
					if ctx.Err() != nil {
						return nil, false
					}
					ov := t.overrides[idx]
					if ov.Used && !t.hiddenNTFSMetadata(idx) && matchStr(ov.Name) {
						candidates = append(candidates, sizedNode{ov.Size, idx})
						if len(candidates) >= maxResults {
							full = true
							break
						}
					}
				}
			}
		} else {
			for i := prefixEnd; i < t.baseCount; i++ {
				if i%4096 == 0 && ctx.Err() != nil {
					return nil, false
				}
				idx := uint32(i)
				if ov, ok := t.overrides[idx]; ok {
					if ov.Used && !t.hiddenNTFSMetadata(idx) && matchStr(ov.Name) {
						candidates = append(candidates, sizedNode{ov.Size, idx})
						if len(candidates) >= maxResults {
							full = true
							break
						}
					}
					continue
				}
				if t.base.bits(idx)&cacheUsedBit == 0 {
					continue
				}
				if _, hit := matchedOffs[t.base.nameOff(idx)]; hit && !t.hiddenNTFSMetadata(idx) {
					candidates = append(candidates, sizedNode{t.base.values(idx).Size, idx})
					if len(candidates) >= maxResults {
						full = true
						break
					}
				}
			}
		}
	}
	if !full {
		for i := range t.entries {
			if i%4096 == 0 && ctx.Err() != nil {
				return nil, false
			}
			e := &t.entries[i]
			idx := uint32(t.baseCount + i)
			if e.Used && !t.hiddenNTFSMetadata(idx) && matchStr(e.Name) {
				candidates = append(candidates, sizedNode{e.Size, idx})
				if len(candidates) >= maxResults {
					break
				}
			}
		}
	}
	return candidates, true
}

func containsASCIIInsensitiveBytes(name []byte, lower string) bool {
	if len(lower) == 0 {
		return true
	}
	if len(lower) > len(name) {
		return false
	}
	for start := 0; start+len(lower) <= len(name); start++ {
		match := true
		for j := range len(lower) {
			b := name[start+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lower[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func patternMatchesBytes(p NamePattern, name []byte) bool {
	if p.Empty() {
		return false
	}
	if !p.wildcard {
		return containsASCIIInsensitiveBytes(name, p.query)
	}
	for _, literal := range p.literals {
		if !containsASCIIInsensitiveBytes(name, literal) {
			return false
		}
	}
	pattern := p.chars
	var prevBuf, currBuf [64]bool
	var prev, curr []bool
	if len(pattern)+1 <= len(prevBuf) {
		prev = prevBuf[:len(pattern)+1]
		curr = currBuf[:len(pattern)+1]
	} else {
		prev = make([]bool, len(pattern)+1)
		curr = make([]bool, len(pattern)+1)
	}
	prev[0] = true
	for j, r := range pattern {
		if r != '*' {
			break
		}
		prev[j+1] = true
	}
	for rem := name; len(rem) > 0; {
		var r rune
		var w int
		if rem[0] < utf8.RuneSelf {
			b := rem[0]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			r, w = rune(b), 1
		} else {
			r, w = utf8.DecodeRune(rem)
		}
		rem = rem[w:]
		clear(curr)
		for j, pat := range pattern {
			if pat == '*' {
				curr[j+1] = prev[j+1] || curr[j]
			} else if pat == '?' || pat == r {
				curr[j+1] = prev[j]
			}
		}
		prev, curr = curr, prev
	}
	return prev[len(pattern)]
}

// ASCIIEqFoldBytes compares an ASCII byte slice against b ignoring ASCII case.
func ASCIIEqFoldBytes(a []byte, b string) bool { return asciiEqFoldBytes(a, b) }

func asciiEqFoldBytes(a []byte, b string) bool {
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

func isNTFSMetaNameBytes(name []byte) bool {
	if len(name) == 0 {
		return false
	}
	c := name[0]
	if c != '$' && c != 'D' && c != 'd' && c != 'P' && c != 'p' && c != 'H' && c != 'h' && c != 'S' && c != 's' {
		return false
	}
	if len(name) >= 4 && asciiEqFoldBytes(name[:4], "$mft") {
		return true
	}
	if len(name) >= 13 && asciiEqFoldBytes(name[:13], "dumpstack.log") {
		return true
	}
	switch len(name) {
	case 5:
		return asciiEqFoldBytes(name, "$boot")
	case 7:
		return asciiEqFoldBytes(name, "$volume") || asciiEqFoldBytes(name, "$bitmap") || asciiEqFoldBytes(name, "$secure") || asciiEqFoldBytes(name, "$upcase") || asciiEqFoldBytes(name, "$extend")
	case 8:
		return asciiEqFoldBytes(name, "$logfile") || asciiEqFoldBytes(name, "$attrdef") || asciiEqFoldBytes(name, "$badclus")
	case 12:
		return asciiEqFoldBytes(name, "pagefile.sys") || asciiEqFoldBytes(name, "hiberfil.sys") || asciiEqFoldBytes(name, "swapfile.sys")
	case 25:
		return asciiEqFoldBytes(name, "system volume information")
	default:
		return false
	}
}

func isDeclutterIgnoredDirNameBytes(name []byte) bool {
	if len(name) == 0 {
		return false
	}
	if name[0] == '.' {
		return true
	}
	for _, b := range name {
		if b >= utf8.RuneSelf {
			return IsDeclutterIgnoredDirName(string(name))
		}
	}
	switch len(name) {
	case 3:
		return asciiEqFoldBytes(name, "out") || asciiEqFoldBytes(name, "bin") || asciiEqFoldBytes(name, "obj") || asciiEqFoldBytes(name, "pkg") || asciiEqFoldBytes(name, "env") || asciiEqFoldBytes(name, "tmp") || asciiEqFoldBytes(name, "doc") || asciiEqFoldBytes(name, "sdk")
	case 4:
		return asciiEqFoldBytes(name, "dist") || asciiEqFoldBytes(name, "pods") || asciiEqFoldBytes(name, "venv") || asciiEqFoldBytes(name, "temp") || asciiEqFoldBytes(name, "logs") || asciiEqFoldBytes(name, "gems") || asciiEqFoldBytes(name, "docs")
	case 5:
		return asciiEqFoldBytes(name, "build") || asciiEqFoldBytes(name, "cache")
	case 6:
		return asciiEqFoldBytes(name, "target") || asciiEqFoldBytes(name, "vendor") || asciiEqFoldBytes(name, "caches") || asciiEqFoldBytes(name, "manual")
	case 7:
		return asciiEqFoldBytes(name, "library") || asciiEqFoldBytes(name, "appdata") || asciiEqFoldBytes(name, "javadoc")
	case 11:
		return asciiEqFoldBytes(name, "deriveddata") || asciiEqFoldBytes(name, "__pycache__")
	case 12:
		return asciiEqFoldBytes(name, "node_modules") || asciiEqFoldBytes(name, "$recycle.bin")
	case 13:
		return asciiEqFoldBytes(name, "site-packages") || asciiEqFoldBytes(name, "documentation")
	case 14:
		return asciiEqFoldBytes(name, "local settings")
	case 16:
		return asciiEqFoldBytes(name, "application data") || asciiEqFoldBytes(name, "bower_components")
	case 19:
		return asciiEqFoldBytes(name, "application support")
	case 25:
		return asciiEqFoldBytes(name, "system volume information")
	default:
		return false
	}
}

// ScanResult carries acquisition counters without coupling the domain to MFT,
// APFS or a live-walk scanner.
type ScanResult struct {
	Volume                                                        VolumeID
	TotalSize, FileCount, DirCount                                uint64
	Dirs                                                          []DirUsage
	Tree                                                          *SizeTree
	ElapsedMS, RecordsRead, RecordsExpected, MFTRunBytes          uint64
	ExtRecords, ExtDataMerged, HardLinks, UniqueSize, UniqueFiles uint64
	// Spill carries a scan that crossed the macOS spill threshold. Tree is nil
	// until BuildMacWalkSpillIndex streams it; the fields are scan metadata, not
	// part of a persisted result.
	Spill        *platform.MacWalkSpill
	SpillRoot    string
	SpillBlocked []string
	// Stale is true when a snapshot is usable for display but needs a
	// successful refresh before it can establish current coverage.
	Stale bool
	// Incomplete is true when bounded incremental replay stopped before
	// catching up to the live journal/event head. The delivered watermark is
	// preserved for subsequent resume, but callers requiring fresh snapshots
	// must not treat an incomplete replay as current.
	Incomplete bool
}

// PruneProof is deletion-time hard-link evidence about the pruned targets.
type PruneProof uint8

const (
	// PruneProofUnknown carries no deletion-time evidence: v7 trees fall back
	// to volume-wide hard-link pessimism.
	PruneProofUnknown PruneProof = iota
	// PruneProofExact means every standalone file target was probed single-link
	// before deletion, so pruning cannot miscount hard-linked bytes.
	PruneProofExact
	// PruneProofMultiLink means deletion-time probing found a multiply-linked
	// or uninspectable file target.
	PruneProofMultiLink
)

// PruneGonePaths returns a display snapshot with confirmed-gone paths removed.
// The boolean reports whether the result needs fresh acquisition before replay.
func (s *ScanResult) PruneGonePaths(gone []string, proof PruneProof) (*ScanResult, bool) {
	if s.Tree == nil {
		return s, false
	}
	tree := s.Tree
	var ids []uint32
	var missingParents []uint32
	for _, path := range gone {
		if id, ok := tree.FindNodeByPath(path); ok && id != tree.Root() {
			ids = append(ids, id)
		} else if tree.ntfs && diskIndexPathWithin(path, tree.volume.Mount) && diskIndexPathKey(path) != diskIndexPathKey(tree.volume.Mount) {
			if parent, ok := tree.FindNodeByPath(filepath.Dir(path)); ok && tree.IsDir(parent) {
				missingParents = append(missingParents, parent)
			}
		}
	}
	uncertain := tree.pruneMayAffectHardLinks(ids, missingParents, proof)
	if len(ids) == 0 && (!uncertain || tree.prunedHardLinks != nil) {
		return s, false
	}
	clone := tree.Clone()
	for _, id := range ids {
		clone.RemoveSubtreeInplace(id)
	}
	if uncertain && clone.prunedHardLinks == nil {
		last := tree.volumeStats()
		clone.prunedHardLinks = &last
	}
	updated := *s
	updated.Tree = clone
	refreshDiskScanTotals(&updated)
	updated.Stale = updated.Stale || uncertain
	return &updated, uncertain
}

func (t *SizeTree) pruneMayAffectHardLinks(ids, missingParents []uint32, proof PruneProof) bool {
	if !t.ntfs || (len(ids) == 0 && len(missingParents) == 0) {
		return false
	}
	if t.prunedHardLinks != nil {
		return true
	}
	// v7 stores directory aggregates without the link-to-parent associations,
	// so the tree itself cannot tell whether the pruned files were linked
	// elsewhere. Positive deletion-time probe evidence is the only honest
	// uncertainty signal: volume-wide hard-link existence holds on every
	// real NTFS volume (WinSxS) and therefore carries no information.
	if len(t.extraParents) == 0 {
		if proof != PruneProofUnknown {
			return proof == PruneProofMultiLink
		}
		return t.FileCountOf(0) != t.CountUsedFiles()
	}
	if len(missingParents) > 0 {
		parents := make(map[uint32]bool, len(missingParents))
		for _, parent := range missingParents {
			parents[parent] = true
		}
		for _, links := range t.extraParents {
			for _, parent := range links {
				if parents[parent] {
					return true
				}
			}
		}
	}
	return t.pruneTouchesKnownHardLinks(ids)
}

func (t *SizeTree) pruneTouchesKnownHardLinks(ids []uint32) bool {
	if len(t.extraParents) == 0 || len(ids) == 0 {
		return false
	}
	removed := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		removed[id] = true
	}
	underRemoved := func(id uint32) bool {
		for range t.nodeCount() {
			if removed[id] {
				return true
			}
			parent, ok := t.ParentOf(id)
			if !ok {
				return false
			}
			id = parent
		}
		return true
	}
	for file, parents := range t.extraParents {
		if underRemoved(file) {
			return true
		}
		for _, parent := range parents {
			if underRemoved(parent) {
				return true
			}
		}
	}
	return false
}

func (s *ScanResult) RemovePath(path string) {
	if s.Tree == nil {
		return
	}
	idx, ok := s.Tree.FindNodeByPath(path)
	if !ok {
		return
	}
	size, files := s.Tree.SizeOf(idx), s.Tree.FileCountOf(idx)
	s.Tree.RemoveSubtree(idx, size, files)
	s.TotalSize = saturatingSub(s.TotalSize, size)
	s.FileCount = saturatingSub(s.FileCount, files)
}
