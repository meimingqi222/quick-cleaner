package app

import (
	"path/filepath"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
)

func prioritizeJunkIndex(trees []*diskindex.SizeTree, fresh *diskindex.SizeTree) []*diskindex.SizeTree {
	return append([]*diskindex.SizeTree{fresh}, trees...)
}

func (r *Root) rememberJunkIndex(tree *diskindex.SizeTree) {
	if tree == nil {
		return
	}
	vol := tree.Volume()
	mount := vol.MountPoint()
	r.searchTrees[mount] = r.preferMappedTree(vol, tree, false)
	if r.searchTreeStale != nil {
		r.searchTreeStale[mount] = false
	}
	r.syncSearchStale()
}

// normMount normalizes a volume mount point while preserving the Unix root "/".
// Mirrors core's P94 mount matching so root volumes are never erased to "".
func normMount(mount string) string {
	mount = filepath.Clean(mount)
	if mount == "/" {
		return mount
	}
	mount = cleaner.Norm(mount)
	if mount == "" || mount == "." {
		return ""
	}
	return mount
}

func mountContainsPath(mount, path string) bool {
	m := normMount(mount)
	if m == "" {
		return false
	}
	if m == "/" {
		return filepath.IsAbs(path)
	}
	return cleaner.AtOrUnder(cleaner.Norm(path), m)
}

func dropMountIndexes(trees []*diskindex.SizeTree, mount string) []*diskindex.SizeTree {
	target := normMount(mount)
	if target == "" || len(trees) == 0 {
		return trees
	}
	var out []*diskindex.SizeTree
	for _, t := range trees {
		if t == nil || normMount(t.Volume().MountPoint()) == target {
			continue
		}
		out = append(out, t)
	}
	return out
}
