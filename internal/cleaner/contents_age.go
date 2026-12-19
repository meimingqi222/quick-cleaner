package cleaner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// ContentsAgeCutoff is the Unix-second cutoff the cleaner applies to the
// contents of dir, or 0 when every leaf is a candidate.
func ContentsAgeCutoff(dir string, now time.Time) int64 {
	return defaultPolicy().contentsCutoff(dir, now)
}

// Windows creation time; extractors often restore an old mtime on a file
// they just wrote, so age must also respect when it appeared here.
func creationSeconds(md os.FileInfo) int64 {
	if runtime.GOOS != "windows" {
		return 0
	}
	born, _ := platform.AppFileTimes(md)
	return born.Unix()
}

func youngerThan(seconds, cutoff int64) bool { return seconds != 0 && seconds >= cutoff }

// MeasureAgedContents weighs exactly what cleanContentsBefore may remove:
// leaves older than cutoff, never links, and SQLite families only when no
// member is recent. The scan shows this, so the selected size matches what
// cleaning can free instead of counting files the age gate will keep.
func MeasureAgedContents(ctx context.Context, dir string, cutoff int64) (size, files, newest uint64, ok bool) {
	md, err := os.Lstat(dir)
	if err != nil || IsLink(md) || !md.IsDir() {
		return 0, 0, 0, false
	}
	var walk func(string)
	walk = func(dir string) {
		entries, _ := os.ReadDir(dir)
		families := map[string][]os.FileInfo{}
		add := func(info os.FileInfo) {
			size = saturatingAddSize(size, platform.AllocatedFileSize(info))
			files++
			if mt := info.ModTime().Unix(); mt > 0 && uint64(mt) > newest {
				newest = uint64(mt)
			}
		}
		recent := func(info os.FileInfo) bool {
			return info.ModTime().Unix() >= cutoff || youngerThan(creationSeconds(info), cutoff)
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			path := filepath.Join(dir, entry.Name())
			info, err := entry.Info()
			if entry.IsDir() {
				info, err = os.Lstat(path)
			}
			if err != nil || IsLink(info) {
				continue
			}
			if info.IsDir() {
				walk(path)
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if key, db := SQLiteFamilyKey(entry.Name()); db {
				families[key] = append(families[key], info)
				continue
			}
			if !recent(info) {
				add(info)
			}
		}
		for _, family := range families {
			keep := false
			for _, info := range family {
				keep = keep || recent(info)
			}
			if !keep {
				for _, info := range family {
					add(info)
				}
			}
		}
	}
	walk(dir)
	return size, files, newest, ctx.Err() == nil
}

func saturatingAddSize(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}
