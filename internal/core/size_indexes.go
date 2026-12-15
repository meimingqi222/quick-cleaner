package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"os"
)

type sizeIndexesKey struct{}

// WithSizeIndexes attaches immutable snapshots for advisory size estimates only.
// Discovery, ownership, target identity and deletion checks must remain live.
func WithSizeIndexes(ctx context.Context, trees []*diskindex.SizeTree) context.Context {
	if len(trees) == 0 {
		return ctx
	}
	return context.WithValue(ctx, sizeIndexesKey{}, indexQuery{trees: append([]*diskindex.SizeTree(nil), trees...)})
}

func indexedSize(ctx context.Context, path string) (uint64, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	query, ok := ctx.Value(sizeIndexesKey{}).(indexQuery)
	if !ok {
		return 0, false
	}
	tree := query.treeFor(path)
	if tree == nil || !tree.CoversSubtree(path) {
		return 0, false
	}
	idx, ok := tree.FindNodeByPath(path)
	if !ok {
		return 0, false
	}
	return tree.SizeOf(idx), true
}

// IndexedDirectorySize returns the cached directory size when path is an existing non-link directory.
func IndexedDirectorySize(ctx context.Context, path string) (uint64, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || cleaner.IsLink(info) {
		return 0, false
	}
	return indexedSize(ctx, path)
}

func indexedDirectorySize(ctx context.Context, path string) (uint64, bool) {
	return IndexedDirectorySize(ctx, path)
}

// WithoutSizeIndexes disables cached size lookups so verification observes live state.
func WithoutSizeIndexes(ctx context.Context) context.Context {
	return context.WithValue(ctx, sizeIndexesKey{}, indexQuery{})
}

func withoutSizeIndexes(ctx context.Context) context.Context {
	return WithoutSizeIndexes(ctx)
}
