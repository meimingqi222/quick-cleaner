package app

import (
	"path/filepath"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

func prioritizeJunkIndex(trees []*core.SizeTree, fresh *core.SizeTree) []*core.SizeTree {
	return append([]*core.SizeTree{fresh}, trees...)
}

func (r *Root) rememberJunkIndex(tree *core.SizeTree) {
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
	mount = core.Norm(mount)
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
	return core.AtOrUnder(core.Norm(path), m)
}

func dropMountIndexes(trees []*core.SizeTree, mount string) []*core.SizeTree {
	target := normMount(mount)
	if target == "" || len(trees) == 0 {
		return trees
	}
	var out []*core.SizeTree
	for _, t := range trees {
		if t == nil || normMount(t.Volume().MountPoint()) == target {
			continue
		}
		out = append(out, t)
	}
	return out
}
