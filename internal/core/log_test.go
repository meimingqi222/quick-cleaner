package core

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProductLogRotatesAboveTwoMegabytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, logFileName)
	payload := bytes.Repeat([]byte("x"), logMaxBytes+1)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	file := openProductLog(dir)
	if file == nil {
		t.Fatal("log did not open")
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(dir, logOldName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old, payload) {
		t.Fatalf("rotated log length = %d", len(old))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatalf("new log size = %d", info.Size())
	}
}

func TestProductLogKeepsFileAtExactLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, logFileName)
	payload := bytes.Repeat([]byte("y"), logMaxBytes)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	file := openProductLog(dir)
	if file == nil {
		t.Fatal("log did not open")
	}
	_ = file.Close()
	if _, err := os.Stat(filepath.Join(dir, logOldName)); !os.IsNotExist(err) {
		t.Fatalf("exact limit rotated: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != logMaxBytes {
		t.Fatalf("size = %d", info.Size())
	}
}

func TestProductLogRestrictsExistingAndRotatedFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, logFileName)
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), logMaxBytes+1), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	f := openProductLog(dir)
	if f == nil {
		t.Fatal("open failed")
	}
	f.Close()
	for _, name := range []string{logFileName, logOldName} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s mode = %o, want 600", name, info.Mode().Perm())
		}
	}
}

func TestProductLogRotatesDuringRuntimeWrites(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 28, 20, 30, 0, 0, time.UTC)
	const limit = 160
	file, size := openProductLogAt(dir, limit, logMaxAge, now)
	if file == nil {
		t.Fatal("log did not open")
	}
	w := &productLogWriter{dir: dir, file: file, size: size, maxBytes: limit, maxAge: logMaxAge, now: func() time.Time { return now }}
	t.Cleanup(w.close)

	for i := 0; i < 6; i++ {
		if _, err := w.Write([]byte(strings.Repeat("a", 40))); err != nil {
			t.Fatal(err)
		}
	}
	w.close()

	cur, err := os.ReadFile(filepath.Join(dir, logFileName))
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(dir, logOldName))
	if err != nil {
		t.Fatal(err)
	}
	if len(cur) == 0 || len(cur) > limit {
		t.Fatalf("active log size = %d, want (0, %d]", len(cur), limit)
	}
	if len(old) == 0 || len(old) > limit {
		t.Fatalf("rotated archive size = %d, want (0, %d]", len(old), limit)
	}
}

func TestProductLogPrunesExpiredArchiveAndKeepsRecent(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 28, 20, 30, 0, 0, time.UTC)
	oldPath := filepath.Join(dir, logOldName)

	// Archive older than retention window must be removed on open.
	if err := os.WriteFile(oldPath, []byte("expired"), 0o600); err != nil {
		t.Fatal(err)
	}
	expired := now.Add(-logMaxAge - time.Hour)
	if err := os.Chtimes(oldPath, expired, expired); err != nil {
		t.Fatal(err)
	}
	file, _ := openProductLogAt(dir, logMaxBytes, logMaxAge, now)
	if file == nil {
		t.Fatal("log did not open")
	}
	_ = file.Close()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expired archive survived open: %v", err)
	}

	// Recent archive within retention window must be preserved.
	if err := os.WriteFile(oldPath, []byte("recent"), 0o600); err != nil {
		t.Fatal(err)
	}
	recent := now.Add(-logMaxAge + time.Hour)
	if err := os.Chtimes(oldPath, recent, recent); err != nil {
		t.Fatal(err)
	}
	file, _ = openProductLogAt(dir, logMaxBytes, logMaxAge, now)
	if file == nil {
		t.Fatal("log did not open")
	}
	_ = file.Close()
	if data, err := os.ReadFile(oldPath); err != nil || string(data) != "recent" {
		t.Fatalf("recent archive not preserved: %q err=%v", string(data), err)
	}
}
