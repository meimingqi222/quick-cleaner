package cleaner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/windows"
)

func TestAncestorLinkCannotAuthorizeCleanup(t *testing.T) {
	root := t.TempDir()
	dest := t.TempDir()
	alias := filepath.Join(root, "alias")
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, dest).CombinedOutput(); err != nil {
		t.Fatalf("create test junction: %v %s", err, out)
	}
	identityWrite(t, filepath.Join(dest, "data"), "user")
	if CleanPath(filepath.Join(alias, "data"), &CleanProgress{}) != CleanFailed {
		t.Fatal("ancestor link accepted")
	}
	if data, err := os.ReadFile(filepath.Join(dest, "data")); err != nil || string(data) != "user" {
		t.Fatal(err)
	}
}

func BenchmarkSharedTemp100k(b *testing.B) {
	for b.Loop() {
		b.StopTimer()
		root := b.TempDir()
		var held []*os.File
		for i := 0; i < 100000; i++ {
			path := filepath.Join(root, strconv.Itoa(i)+".tmp")
			if err := os.WriteFile(path, []byte("temporary"), 0600); err != nil {
				b.Fatal(err)
			}
			if i%10000 == 0 {
				f, err := os.Open(path)
				if err != nil {
					b.Fatal(err)
				}
				held = append(held, f)
			}
		}
		p := NewCleanProgress(100000, 0)
		b.StartTimer()
		CleanDirContents(root, p, nil)
		b.StopTimer()
		b.Log(p.ReasonSummary())
		for _, f := range held {
			f.Close()
			if p.Reasons()[f.Name()] != FailInUse {
				b.Fatal(f.Name())
			}
		}
		left, err := os.ReadDir(root)
		if err != nil || len(left) != 10 || p.Snapshot().Files != 99990 {
			b.Fatal(len(left), err, p.Snapshot())
		}
		b.StartTimer()
	}
}

func TestShortPathChecksExpandedWhitelist(t *testing.T) {
	root := filepath.Join(t.TempDir(), "long disposable test folder")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	full, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		t.Skip("8.3 names unavailable")
	}
	short := windows.UTF16ToString(buf[:n])
	if Norm(short) == Norm(full) {
		t.Skip("no short alias")
	}
	old := CurrentWhitelist()
	defer ReloadWhitelist(old)
	ReloadWhitelist([]string{full})
	if new(CleanProgress).safeParents(short, true) {
		t.Fatal("alias bypassed whitelist")
	}
	ReloadWhitelist(nil)
	if !new(CleanProgress).safeParents(short, true) {
		t.Fatal("unprotected short temp path refused")
	}
}

func TestFailedCompanionPreservesMain(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "cache.db")
	wal := main + "-wal"
	identityWrite(t, main, "main")
	identityWrite(t, wal, "wal")
	p := new(CleanProgress)
	entries, _, _, err := enumerateCleanEntries(root, p)
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(wal)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	failed := cleanFileFamilyProbing(entries, p, func(string) bool { return false }, nil)
	if len(failed) != 2 || p.Files.Load() != 0 || p.Reasons()[main] != FailInUse {
		t.Fatal(failed, p.Snapshot(), p.Reasons())
	}
	if _, err := os.Stat(main); err != nil {
		t.Fatal(err)
	}
}
