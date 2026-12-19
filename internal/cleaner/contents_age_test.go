package cleaner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgedMeasurementMatchesWhatCleaningFrees(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-24 * time.Hour)
	if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	old := cutoff.Add(-time.Hour)
	stamps := map[string]time.Time{
		"old.bin": old, "new.bin": now, "nested/old.bin": old, "nested/new.bin": now,
		"stale.db": old, "stale.db-wal": old, "live.db": old, "live.db-wal": now,
	}
	for name, stamp := range stamps {
		path := filepath.Join(root, name)
		identityWrite(t, path, "fixture-"+name)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		setCreationTime(t, path, stamp)
	}
	setCreationTime(t, filepath.Join(root, "nested"), old)
	size, files, _, ok := MeasureAgedContents(context.Background(), root, cutoff.Unix())
	if !ok || files != 4 {
		t.Fatalf("measured files=%d ok=%v, want the 4 leaves the cleaner may remove", files, ok)
	}
	p := NewCleanProgress(files, size)
	var skipped []string
	cleanContentsBefore(root, p, cutoff.Unix(), func(path string, res CleanResult) {
		if res == CleanSkipped {
			skipped = append(skipped, path)
		}
	})
	if got := p.Files.Load(); got != files {
		t.Fatalf("cleaned %d files, measured %d", got, files)
	}
	if got := p.Bytes.Load(); got != size {
		t.Fatalf("freed %d bytes, measured %d", got, size)
	}
	if len(skipped) != 0 {
		t.Fatalf("recent leaves reported as skipped leftovers: %v", skipped)
	}
	for _, name := range []string{"new.bin", "nested/new.bin", "live.db", "live.db-wal"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(name, err)
		}
	}
}
