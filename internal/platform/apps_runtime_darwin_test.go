package platform

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMacRuntimeBundleIDsUsesExecutableIdentity(t *testing.T) {
	root := t.TempDir()
	java := filepath.Join(root, "jdk", "bin", "java")
	if err := os.MkdirAll(filepath.Dir(java), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(java, []byte("binary"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "jdk", "bin", "linked-java")
	if err := os.Symlink(java, link); err != nil {
		t.Fatal(err)
	}
	ids := macRuntimeBundleIDsWith(context.Background(), []string{filepath.Join(root, "jdk", "bin", "*")}, func(path string) (string, bool) {
		if path == java {
			return "net.java.openjdk.java", true
		}
		return "com.example.invalid", true
	})
	if _, ok := ids["net.java.openjdk.java"]; !ok || len(ids) != 1 {
		t.Fatalf("runtime identities=%v", ids)
	}
}

func TestParseCodesignIdentifier(t *testing.T) {
	if id, ok := parseCodesignIdentifier([]byte("Identifier=net.java.openjdk.java\nTeamIdentifier=UBF8T346G9\n")); !ok || id != "net.java.openjdk.java" {
		t.Fatalf("id=%q ok=%v", id, ok)
	}
	if _, ok := parseCodesignIdentifier([]byte("TeamIdentifier=none\n")); ok {
		t.Fatal("missing identifier accepted")
	}
}
