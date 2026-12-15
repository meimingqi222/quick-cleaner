//go:build darwin || linux || windows

package diskindex

import (
	"fmt"
	"testing"
)

func testTagBit(tags []uint64, idx uint32) bool {
	word := idx >> 6
	if int(word) >= len(tags) {
		return false
	}
	return tags[word]&(1<<(idx&63)) != 0
}

func TestMappedDiscoveryFlagsAndTagsAvoidNameAllocations(t *testing.T) {
	cache, err := NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volume := VolumeFromMountPoint(diskCacheVolumeDir(t))
	entries := []TreeIndexEntry{{Used: true, IsDir: true, Name: "/"}, {Used: true, IsDir: true, Name: "tagged"}, {Used: true, Parent: 1, Name: "CaCheDiR.TaG", Size: 16}}
	for i := range 512 {
		entries = append(entries, TreeIndexEntry{Used: true, IsDir: true, Name: fmt.Sprintf("directory-with-a-long-name-%04d", i)}, TreeIndexEntry{Used: true, Name: fmt.Sprintf("ordinary-file-with-a-long-name-%04d", i), Size: 1})
	}
	if _, err = cache.Save(volume, NewSizeTree(volume, entries), 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(volume)
	if err != nil {
		t.Fatal(err)
	}
	tree := loaded.Scan.Tree
	t.Cleanup(tree.CloseMapped)
	if allocs := testing.AllocsPerRun(3, func() {
		for i := 0; i < tree.NodeCount(); i++ {
			_ = tree.Valid(uint32(i))
			_ = tree.IsDir(uint32(i))
		}
	}); allocs > 0 {
		t.Errorf("mapped flags allocated names: %.0f allocations", allocs)
	}
	var tags []uint64
	if allocs := testing.AllocsPerRun(3, func() { tags = tree.CacheTagBits() }); allocs > 2 {
		t.Errorf("mapped tag scan allocated names: %.0f allocations", allocs)
	}
	if !testTagBit(tags, 1) {
		t.Fatal("mapped mixed-case tag was not found")
	}
	// Overrides and appended nodes must take precedence over the immutable base.
	tag := tree.slot(2)
	tag.Name = "ordinary-file"
	tree.setSlot(2, tag)
	if testTagBit(tree.CacheTagBits(), 1) {
		t.Fatal("mapped tag name override ignored")
	}
	tag.Name = "CACHEDIR.TAG"
	tag.Parent = 0
	tree.setSlot(2, tag)
	if tags := tree.CacheTagBits(); !testTagBit(tags, 0) || testTagBit(tags, 1) {
		t.Fatal("mapped tag parent override ignored")
	}
	dir := tree.slot(1)
	dir.Used = false
	tree.setSlot(1, dir)
	tree.entries = append(tree.entries, treeSlot{TreeIndexEntry: TreeIndexEntry{Used: true, IsDir: true, Name: "added"}}, treeSlot{TreeIndexEntry: TreeIndexEntry{Used: true, Parent: uint32(tree.baseCount), Name: "CACHEDIR.TAG", Size: 1}})
	tags = tree.CacheTagBits()
	if tree.Valid(1) || tree.IsDir(1) || testTagBit(tags, 1) {
		t.Fatal("mapped tombstone or renamed tag ignored")
	}
	if !tree.IsDir(uint32(tree.baseCount)) || !testTagBit(tags, uint32(tree.baseCount)) {
		t.Fatal("appended tagged directory ignored")
	}
	if tree.Valid(uint32(tree.NodeCount())) || tree.IsDir(uint32(tree.NodeCount())) {
		t.Fatal("out-of-range node accepted")
	}
	ordinary := tree.slot(4)
	ordinary.Name, ordinary.Parent = "CACHEDIR.TAG", 3
	tree.setSlot(4, ordinary)
	if !testTagBit(tree.CacheTagBits(), 3) {
		t.Fatal("ordinary base node renamed to tag was ignored")
	}
	ordinary.Used = false
	tree.setSlot(4, ordinary)
	if testTagBit(tree.CacheTagBits(), 3) {
		t.Fatal("tombstoned tag was retained")
	}
	ordinary.Used, ordinary.IsDir = true, true
	tree.setSlot(4, ordinary)
	if testTagBit(tree.CacheTagBits(), 3) {
		t.Fatal("directory named as a tag was accepted")
	}
}

func BenchmarkMappedCacheTagScan(b *testing.B) {
	v := VolumeFromMountPoint(b.TempDir())
	cache, err := NewDiskIndexCache(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	entries := spillEntries(200_000, 16)
	entries = append(entries, TreeIndexEntry{Used: true, Parent: 16, Name: "CaCheDiR.TaG", Size: 16})
	if _, err := cache.Save(v, NewSizeTree(v, entries), 1); err != nil {
		b.Fatal(err)
	}
	loaded, err := cache.Load(v)
	if err != nil {
		b.Fatal(err)
	}
	tree := loaded.Scan.Tree
	b.Cleanup(tree.CloseMapped)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if tags := tree.CacheTagBits(); !testTagBit(tags, 16) {
			b.Fatal("mixed case tag lost")
		}
	}
}
