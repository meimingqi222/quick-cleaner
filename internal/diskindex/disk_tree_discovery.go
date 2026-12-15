package diskindex

// DirCSR stores compact child-directory adjacency lists built for a heap SizeTree.
type DirCSR struct {
	start []uint32
	at    []uint32
}

// Children returns the live child directory indices for dir, or nil if empty/out of range.
func (c DirCSR) Children(dir uint32) []uint32 {
	if int(dir)+1 >= len(c.start) {
		return nil
	}
	return c.at[c.start[dir]:c.start[dir+1]]
}

// BuildDiscoveryIndex prepares the CSR directory adjacency index (for heap trees)
// and parent-directory bitset for CACHEDIR.TAG markers without copying strings.
func (t *SizeTree) BuildDiscoveryIndex() (DirCSR, []uint64, bool) {
	if t == nil || t.baseCount != 0 {
		return DirCSR{}, t.CacheTagBits(), false
	}
	entries := t.entries
	n := len(entries)
	counts := make([]uint32, n)
	tags := make([]uint64, (n+63)>>6)
	for i := range entries {
		e := &entries[i]
		if e.Used && !e.IsDir && e.Parent != uint32(i) && IsCacheDirTagName(e.Name) {
			p := e.Parent
			if int(p) < n && entries[p].Used && entries[p].IsDir {
				tags[p>>6] |= 1 << (p & 63)
			}
		}
		if i == 0 {
			continue
		}
		if p, ok := heapDirEdge(entries, i); ok {
			counts[p]++
		}
	}
	start := make([]uint32, n+1)
	var sum uint32
	for i := 0; i < n; i++ {
		start[i] = sum
		sum += counts[i]
	}
	start[n] = sum
	at := make([]uint32, sum)
	cursor := make([]uint32, n)
	copy(cursor, start[:n])
	for i := 1; i < n; i++ {
		p, ok := heapDirEdge(entries, i)
		if !ok {
			continue
		}
		at[cursor[p]] = uint32(i)
		cursor[p]++
	}
	return DirCSR{start: start, at: at}, tags, true
}

func heapDirEdge(entries []treeSlot, i int) (uint32, bool) {
	e := &entries[i]
	if !e.Used || !e.IsDir {
		return 0, false
	}
	p := e.Parent
	if p == uint32(i) || int(p) >= len(entries) || !entries[p].Used || !entries[p].IsDir {
		return 0, false
	}
	return p, true
}

// CacheTagBits returns a parent-directory bitset marking live directories that
// directly contain a CACHEDIR.TAG file, reading mapped bases zero-copy.
func (t *SizeTree) CacheTagBits() []uint64 {
	if t == nil {
		return nil
	}
	n := t.nodeCount()
	tags := make([]uint64, (n+63)>>6)
	if t.base != nil {
		mark := func(idx, parent uint32) {
			if parent != idx && uint64(parent) < uint64(n) && t.IsDir(parent) {
				tags[parent>>6] |= 1 << (parent & 63)
			}
		}
		// Base candidates were named during full load validation. Every
		// mutable slot is checked separately, including newly named tags.
		for _, idx := range t.base.cacheTagNodes() {
			if _, changed := t.overrides[idx]; !changed {
				mark(idx, t.base.bits(idx)&cacheParentMask)
			}
		}
		for idx, e := range t.overrides {
			if int(idx) < t.baseCount && e.Used && !e.IsDir && IsCacheDirTagName(e.Name) {
				mark(idx, e.Parent)
			}
		}
		for i, e := range t.entries {
			if e.Used && !e.IsDir && IsCacheDirTagName(e.Name) {
				mark(uint32(t.baseCount+i), e.Parent)
			}
		}
		return tags
	}
	for i := 0; i < n; i++ {
		idx := uint32(i)
		if t.nodeFlags(idx)&(cacheUsedBit|cacheDirBit) != cacheUsedBit || !t.hasCacheDirTagName(idx) {
			continue
		}
		p := t.slotValues(idx).Parent
		if p == idx || int(p) >= n || !t.IsDir(p) {
			continue
		}
		tags[p>>6] |= 1 << (p & 63)
	}
	return tags
}

func (t *SizeTree) hasCacheDirTagName(idx uint32) bool {
	if int(idx) < t.baseCount {
		if slot, ok := t.overrides[idx]; ok {
			return IsCacheDirTagName(slot.Name)
		}
		return t.base.nameEqualFold(idx, "CACHEDIR.TAG")
	}
	return IsCacheDirTagName(t.entries[int(idx)-t.baseCount].Name)
}

// HasCacheDirTagFile reports whether live directory dir lists a CACHEDIR.TAG file.
func (t *SizeTree) HasCacheDirTagFile(dir uint32) bool {
	if t == nil || int(dir) >= t.nodeCount() {
		return false
	}
	if t.baseCount == 0 {
		if int(dir) >= len(t.entries) || !t.entries[dir].Used {
			return false
		}
		v := t.childList(dir)
		for i := 0; i < v.len(); i++ {
			child := v.at(i)
			if int(child) >= len(t.entries) {
				continue
			}
			e := &t.entries[child]
			if e.Used && !e.IsDir && IsCacheDirTagName(e.Name) {
				return true
			}
		}
		return false
	}
	if !t.Valid(dir) {
		return false
	}
	const liveFileMask = cacheUsedBit | cacheDirBit
	n := uint64(t.nodeCount())
	v := t.childList(dir)
	for i := 0; i < v.len(); i++ {
		child := v.at(i)
		if uint64(child) < n && t.nodeFlags(child)&liveFileMask == cacheUsedBit && t.hasCacheDirTagName(child) {
			return true
		}
	}
	return false
}

// NodeCount returns the total slot count of t.
func (t *SizeTree) NodeCount() int {
	if t == nil {
		return 0
	}
	return t.nodeCount()
}

// ForEachChildDir invokes fn for each live child directory of dir until fn returns false.
func (t *SizeTree) ForEachChildDir(dir uint32, fn func(child uint32) bool) {
	if t == nil || int(dir) >= t.nodeCount() {
		return
	}
	v := t.childList(dir)
	if t.baseCount == 0 {
		entries := t.entries
		for i := 0; i < v.len(); i++ {
			child := v.at(i)
			if int(child) < len(entries) && entries[child].Used && entries[child].IsDir {
				if !fn(child) {
					return
				}
			}
		}
		return
	}
	const liveDir = cacheUsedBit | cacheDirBit
	n := uint64(t.nodeCount())
	for i := 0; i < v.len(); i++ {
		child := v.at(i)
		if uint64(child) < n && t.nodeFlags(child)&liveDir == liveDir {
			if !fn(child) {
				return
			}
		}
	}
}

// MatchNodeName tests a live node's name without allocating a string copy on mapped base nodes.
func (t *SizeTree) MatchNodeName(idx uint32, onBytes func([]byte) bool, onString func(string) bool) bool {
	if t == nil || uint64(idx) >= uint64(t.nodeCount()) {
		return false
	}
	return t.matchNodeName(idx, onBytes, onString)
}

// AnyChildFileMatches reports whether any live regular-file child of dir matches
// the supplied name predicates, using zero-copy byte matching on mapped bases.
func (t *SizeTree) AnyChildFileMatches(dir uint32, onBytes func([]byte) bool, onString func(string) bool) bool {
	if t == nil || int(dir) >= t.nodeCount() {
		return false
	}
	v := t.childList(dir)
	if t.baseCount == 0 {
		entries := t.entries
		for i := 0; i < v.len(); i++ {
			child := v.at(i)
			if int(child) >= len(entries) {
				continue
			}
			e := &entries[child]
			if !e.Used || e.IsDir {
				continue
			}
			if onString(e.Name) {
				return true
			}
		}
		return false
	}
	const liveFileMask = cacheUsedBit | cacheDirBit
	n := uint64(t.nodeCount())
	for i := 0; i < v.len(); i++ {
		child := v.at(i)
		if uint64(child) >= n || t.nodeFlags(child)&liveFileMask != cacheUsedBit {
			continue
		}
		if t.matchNodeName(child, onBytes, onString) {
			return true
		}
	}
	return false
}

// CloseMapped releases any read-only memory mapping held by t's base index.
func (t *SizeTree) CloseMapped() {
	if t != nil && t.base != nil && t.base.mapped != nil {
		t.base.mapped.close()
	}
}
