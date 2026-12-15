package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskIndexPolicyWiredFromCore(t *testing.T) {
	prev := CurrentWhitelist()
	t.Cleanup(func() { ReloadWhitelist(prev) })
	ReloadWhitelist(nil)

	root := t.TempDir()
	secretDir := filepath.Join(root, "secret")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := AddWhitelist(secretDir); !ok {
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

	gotFiles := NewFSIndexEngine(nil).QueryFiles(context.Background(), NewQueryFilter([]string{root}))
	if len(gotFiles) != 1 || gotFiles[0].Path != openFile {
		t.Fatalf("QueryFiles = %+v, want only %s (protected/whitelisted filtered)", gotFiles, openFile)
	}

	tree := NewSizeTree(VolumeFromMountPoint(root), []TreeIndexEntry{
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
