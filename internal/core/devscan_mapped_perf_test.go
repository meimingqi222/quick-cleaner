//go:build darwin || linux || windows

package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestMappedDiscoverBuildArtifactsMatchesHeapTree(t *testing.T) {
	root, err := os.MkdirTemp("", "qc-volume-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	write := func(rel, data string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("rust/Cargo.toml", "[package]")
	write("rust/target/data", "rust output")
	write("dotnet/App.CSPROJ", "project")
	write("dotnet/bin/data", "dotnet output")
	write("js/package.json", `{}`)
	write("js/node_modules/pkg/index.js", "module")
	write("tagged/CACHEDIR.TAG", "Signature: 8a477f597d28d172789f06886806bc55\n")
	write("tagged/blob", "cached")
	write("plain/ordinary.txt", "keep")

	var snaps []diskindex.TreeSnapshotEntry
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		md, err := entry.Info()
		if err != nil {
			return err
		}
		size := uint64(0)
		if !md.IsDir() {
			size = diskindex.AllocatedBytes(md)
		}
		snaps = append(snaps, diskindex.TreeSnapshotEntry{Path: path, IsDir: md.IsDir(), Size: size})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	volume := diskindex.VolumeFromMountPoint(root)
	heapTree := diskindex.SizeTreeFromSnapshot(volume, snaps)
	cache, err := diskindex.NewDiskIndexCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Save(volume, heapTree, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load(volume)
	if err != nil {
		t.Fatal(err)
	}
	mapped := loaded.Scan.Tree
	t.Cleanup(mapped.CloseMapped)

	rules, err := rules.CurrentRules()
	if err != nil {
		t.Fatal(err)
	}
	collectPaths := func(items []ScanItem) []string {
		out := make([]string, len(items))
		for i, item := range items {
			out[i] = item.Path
		}
		sort.Strings(out)
		return out
	}
	want := collectPaths(DiscoverBuildArtifacts(context.Background(), rules, nil, heapTree))
	got := collectPaths(DiscoverBuildArtifacts(context.Background(), rules, nil, mapped))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mapped DiscoverBuildArtifacts = %v, want %v", got, want)
	}
}
