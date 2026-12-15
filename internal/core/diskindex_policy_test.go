package core

import (
	"context"
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/diskindex"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskIndexPolicyWiredFromCore(t *testing.T) {
	prev := cleaner.CurrentWhitelist()
	t.Cleanup(func() { cleaner.ReloadWhitelist(prev) })
	cleaner.ReloadWhitelist(nil)

	root := t.TempDir()
	secretDir := filepath.Join(root, "secret")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := cleaner.AddWhitelist(secretDir); !ok {
		t.Fatal("AddWhitelist failed")
	}

	hiddenFile := filepath.Join(secretDir, "hidden.bin")
	openFile := filepath.Join(root, "open.bin")
	metaFile := filepath.Join(root, "pagefile.sys")
	for _, p := range []string{hiddenFile, openFile, metaFile} {
		if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	gotFiles := diskindex.NewFSIndexEngine(nil).QueryFiles(context.Background(), diskindex.NewQueryFilter([]string{root}))
	if len(gotFiles) != 1 || gotFiles[0].Path != openFile {
		t.Fatalf("QueryFiles = %+v, want only %s (protected/whitelisted filtered)", gotFiles, openFile)
	}

	tree := diskindex.NewSizeTree(diskindex.VolumeFromMountPoint(root), []diskindex.TreeIndexEntry{
		{Name: root, IsDir: true, Used: true},
		{Parent: 0, Name: "secret", IsDir: true, Used: true},
		{Parent: 1, Name: "hidden.bin", Size: 10_000, Used: true},
		{Parent: 0, Name: "open.bin", Size: 100, Used: true},
	})
	largest := tree.LargestFiles(5)
	if len(largest) != 1 || largest[0].Name != "open.bin" {
		t.Fatalf("LargestFiles = %+v, want open.bin only (whitelisted subtree hidden)", largest)
	}
}
