package core

import (
	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"os"
	"path/filepath"
	"testing"
)

func identityWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func identityCapture(t *testing.T, path string) cleaner.TargetIdentity {
	t.Helper()
	id, ok := cleaner.CaptureIdentity(path)
	if !ok {
		t.Fatalf("capture %s failed", path)
	}
	return id
}

func TestFrozenArbitrarySelectionRejectsReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target")
	identityWrite(t, path, "old")
	target := CaptureArbitraryTarget(path)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	identityWrite(t, path, "new content")
	r := CleanArbitraryItems([]ArbitraryTarget{target}, cleaner.Permanent, &cleaner.CleanProgress{})
	if r.OK != 0 || len(r.Failed) != 1 {
		t.Fatalf("replacement report=%+v", r)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "new content" {
		t.Fatalf("replacement lost: %q %v", content, err)
	}
}
