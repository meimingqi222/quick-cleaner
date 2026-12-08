package platform

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// macRuntimeJavaGlobs covers the standard JDK installation roots. These are
// runtimes, not application bundles, so Spotlight's application inventory never
// sees their embedded code-signing identity.
func macRuntimeJavaGlobs(home string) []string {
	return []string{
		filepath.Join(home, "Library/Java/JavaVirtualMachines/*/Contents/Home/bin/java"),
		"/Library/Java/JavaVirtualMachines/*/Contents/Home/bin/java",
		"/opt/homebrew/opt/openjdk*/libexec/openjdk.jdk/Contents/Home/bin/java",
		"/usr/local/opt/openjdk*/libexec/openjdk.jdk/Contents/Home/bin/java",
		"/opt/homebrew/Cellar/openjdk*/*/libexec/openjdk.jdk/Contents/Home/bin/java",
		"/usr/local/Cellar/openjdk*/*/libexec/openjdk.jdk/Contents/Home/bin/java",
	}
}

// MacRuntimeBundleIDs returns executable code-signing identities for installed
// language runtimes. It is best effort: an unreadable runtime must not block the
// orphan scan or turn an unknown identity into deletion evidence.
func MacRuntimeBundleIDs(ctx context.Context) map[string]struct{} {
	home, _ := UserHome()
	return macRuntimeBundleIDsWith(ctx, macRuntimeJavaGlobs(home), func(path string) (string, bool) {
		run, ok := RunCommandTreeContext(ctx, exec.Command("/usr/bin/codesign", "-d", "--verbose=4", path), 3*time.Second)
		if !ok {
			return "", false
		}
		return parseCodesignIdentifier(append(run.Stdout, run.Stderr...))
	})
}

func macRuntimeBundleIDsWith(ctx context.Context, globs []string, identify func(string) (string, bool)) map[string]struct{} {
	ids := map[string]struct{}{}
	for _, pattern := range globs {
		if ctx.Err() != nil {
			return ids
		}
		matches, _ := filepath.Glob(pattern)
		for _, path := range matches {
			if ctx.Err() != nil {
				return ids
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			id, ok := identify(path)
			id = strings.TrimSpace(id)
			if ok && ValidBundleID(id) {
				ids[strings.ToLower(id)] = struct{}{}
			}
		}
	}
	return ids
}

func parseCodesignIdentifier(out []byte) (string, bool) {
	for line := range strings.SplitSeq(string(out), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "Identifier="); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}
