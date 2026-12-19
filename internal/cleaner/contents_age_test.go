package cleaner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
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
	// Measurement is an upper bound: a SQLite family whose vacancy cannot be
	// proven stays behind as a failure, so on probes without /proc access the
	// two aged database files are kept instead of freed.
	wantFiles, wantBytes := files, size
	var keptExtra []string
	if _, known := IsOpen(filepath.Join(root, "new.bin")); !known {
		wantFiles = 2
		var familyBytes uint64
		for _, name := range []string{"stale.db", "stale.db-wal"} {
			info, err := os.Lstat(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			familyBytes += platform.AllocatedFileSize(info)
		}
		wantBytes = size - familyBytes
		keptExtra = []string{"stale.db", "stale.db-wal"}
	}
	if got := p.Files.Load(); got != wantFiles {
		t.Fatalf("cleaned %d files, measured %d", got, files)
	}
	if got := p.Bytes.Load(); got != wantBytes {
		t.Fatalf("freed %d bytes, measured %d", got, size)
	}
	if len(skipped) != 0 {
		t.Fatalf("recent leaves reported as skipped leftovers: %v", skipped)
	}
	for _, name := range append([]string{"new.bin", "nested/new.bin", "live.db", "live.db-wal"}, keptExtra...) {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(name, err)
		}
	}
}
