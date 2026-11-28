//go:build windows

package platform

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"time"
)

// WindowsSubtreeEntry is one parent-first entry produced by WalkWindowsSubtree.
// Size is logical file length to match MFT scanning semantics.
type WindowsSubtreeEntry struct {
	Parent uint32
	Name   string
	IsDir  bool
	Size   uint64
	Mtime  uint32
}

// WindowsSubtreeResult holds a scanned Windows directory subtree and any nested
// directories that could not be enumerated (blocked coverage).
type WindowsSubtreeResult struct {
	Entries    []WindowsSubtreeEntry
	Incomplete []string
}

// WalkWindowsSubtree iteratively scans root for incremental subtree updates.
// It never follows symlinks, junctions, or other reparse points, reads child
// metadata from FindNextFile without opening locked files, and records
// unreadable nested directories in Incomplete while propagating root errors.
func WalkWindowsSubtree(ctx context.Context, root string) (WindowsSubtreeResult, error) {
	if err := ctx.Err(); err != nil {
		return WindowsSubtreeResult{}, err
	}
	root = filepath.Clean(root)
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return WindowsSubtreeResult{}, err
	}
	rootName := filepath.Base(root)
	if vol := filepath.VolumeName(root); vol != "" && root == vol+string(filepath.Separator) {
		rootName = vol
	}
	rootEntry := WindowsSubtreeEntry{
		Parent: 0,
		Name:   rootName,
		IsDir:  rootInfo.IsDir(),
		Mtime:  clampWindowsMtime(rootInfo.ModTime()),
	}
	if !rootInfo.IsDir() {
		if !DevEnvStorageIsReparse(rootInfo) {
			rootEntry.Size = logicalFileSize(rootInfo)
		}
		return WindowsSubtreeResult{Entries: []WindowsSubtreeEntry{rootEntry}}, nil
	}
	// Do not descend through a reparse-point root (symlink/junction).
	if DevEnvStorageIsReparse(rootInfo) {
		return WindowsSubtreeResult{Entries: []WindowsSubtreeEntry{rootEntry}}, nil
	}

	rootChildren, err := os.ReadDir(root)
	if err != nil {
		// Propagate root enumeration errors (including os.ErrPermission) so the
		// caller retains the old subtree as uncertain instead of replacing it.
		return WindowsSubtreeResult{}, err
	}

	result := WindowsSubtreeResult{
		Entries: make([]WindowsSubtreeEntry, 1, 1+len(rootChildren)),
	}
	result.Entries[0] = rootEntry

	type walkFrame struct {
		path    string
		idx     uint32
		entries []os.DirEntry
	}
	stack := []walkFrame{{path: root, idx: 0, entries: rootChildren}}
	recordedIncomplete := make(map[string]struct{})
	markIncomplete := func(dirPath string) {
		if _, exists := recordedIncomplete[dirPath]; exists {
			return
		}
		recordedIncomplete[dirPath] = struct{}{}
		result.Incomplete = append(result.Incomplete, dirPath)
	}

	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return WindowsSubtreeResult{}, err
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		entries := top.entries
		if entries == nil {
			var readErr error
			entries, readErr = os.ReadDir(top.path)
			if readErr != nil {
				if errors.Is(readErr, os.ErrNotExist) {
					continue
				}
				markIncomplete(top.path)
				continue
			}
		}

		// Collect child subdirectories in order, then push in reverse so the
		// iterative stack visits them in deterministic directory order.
		var childFrames []walkFrame
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return WindowsSubtreeResult{}, err
			}
			name := entry.Name()
			if name == "" || name == "." || name == ".." {
				continue
			}
			// On Windows, entry.Info() reads cached WIN32_FIND_DATA from
			// FindNextFile without calling CreateFile, avoiding sharing violations
			// on exclusively locked files such as pagefile.sys.
			info, infoErr := entry.Info()
			if infoErr != nil {
				if errors.Is(infoErr, os.ErrNotExist) {
					continue
				}
				markIncomplete(top.path)
				continue
			}
			if len(result.Entries) >= math.MaxUint32 {
				return WindowsSubtreeResult{}, errors.New("windows subtree entry count exceeds uint32")
			}

			isReparse := DevEnvStorageIsReparse(info)
			isDir := info.IsDir()
			childIdx := uint32(len(result.Entries))
			child := WindowsSubtreeEntry{
				Parent: top.idx,
				Name:   name,
				IsDir:  isDir,
				Mtime:  clampWindowsMtime(info.ModTime()),
			}
			if !isDir && !isReparse {
				child.Size = logicalFileSize(info)
			}
			result.Entries = append(result.Entries, child)

			if isDir && !isReparse {
				childFrames = append(childFrames, walkFrame{
					path: filepath.Join(top.path, name),
					idx:  childIdx,
				})
			}
		}
		for i := len(childFrames) - 1; i >= 0; i-- {
			stack = append(stack, childFrames[i])
		}
	}

	return result, nil
}

func clampWindowsMtime(t time.Time) uint32 {
	sec := t.Unix()
	if sec <= 0 {
		return 0
	}
	if uint64(sec) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(sec)
}
