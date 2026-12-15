package diskindex

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

func fmtBytesBinary(bytes uint64) string {
	b := float64(bytes)
	const kb = 1024.0
	const mb = kb * 1024
	const gb = mb * 1024
	const tb = gb * 1024
	switch {
	case b >= tb:
		return fmt.Sprintf("%.2f TB", b/tb)
	case b >= gb:
		return fmt.Sprintf("%.2f GB", b/gb)
	case b >= mb:
		return fmt.Sprintf("%.1f MB", b/mb)
	case b >= kb:
		return fmt.Sprintf("%.0f KB", b/kb)
	default:
		return strconv.FormatUint(bytes, 10) + " B"
	}
}

// ScanVolume never requests elevation or substitutes a partial directory walk
// for an unreadable raw NTFS volume.
func ScanVolume(ctx context.Context, volume VolumeID, topN int) (ScanResult, error) {
	started := time.Now()
	label := volume.Display()
	if letter, ok := volume.DriveLetter(); ok {
		label = string(letter)
	}
	raw, err := platform.ScanMFT(ctx, volume)
	if err != nil {
		log.Printf("MFT 解析 %s: 失败 %v，已耗时 %s", label, err, time.Since(started))
		return ScanResult{}, err
	}
	var built mftBuildTimes
	result, err := buildMFTScanResult(ctx, raw, topN, &built)
	if err != nil {
		log.Printf("MFT 解析 %s: 失败 %v，已耗时 %s", label, err, time.Since(started))
		return ScanResult{}, err
	}
	result.ElapsedMS = uint64(time.Since(started).Milliseconds())
	log.Printf(
		"MFT 解析 %s: 完成 %s（开卷 %s / 卷信息 %s / 首记录 %s / run list %s / 读盘 %s / 解析 %s / 扩展并回 %s / 聚合 %s / 建树 %s），扩展记录 %d，读入 %s，记录 %d/%d，%d 文件 / %d 目录，占用 %s",
		label, time.Since(started),
		raw.Timings.Open, raw.Timings.Volume, raw.Timings.First, raw.Timings.Runs, raw.Timings.Read, raw.Timings.Parse,
		built.Merge, built.Aggregate, built.Tree,
		result.ExtRecords, fmtBytesBinary(raw.BytesRead), result.RecordsRead, result.RecordsExpected,
		result.FileCount, result.DirCount, fmtBytesBinary(result.TotalSize),
	)
	return result, nil
}
