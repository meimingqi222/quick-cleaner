# Agent Note: USN 回放失败保留文件引用号和解析错误

Status: implemented

## Problem

C 盘增量回放连续触发整卷重建。原日志只有 `UnresolvedFRN`，无法判断是名称无效、父级链断裂，还是 Win32 查询失败。

## Decision

`internal/platform/usn.go` 在首条必须回退的记录上报告 USN、文件和父目录引用号、原因位及解析失败环节。`internal/platform/usn_windows.go` 将 `OpenFileById` 和 `FileNameInfo` 的错误传到回放层。卷索引通过现有日志记录回退原因。

2026-12-02：`ReduceUSNRecords` 对仅改大小写的同路径候选去重时按 `rec.USN` 降序优先，避免合并（coalesced）后的连续重命名因保留首次切片位置 `seq` 而丢失最新拼写。

## Alternatives considered

逐条记录父目录查询会放大活跃卷的日志量，还可能暴露路径。只在整卷回退时输出数字标识和错误即可定位日志记录。

## Consequences

缺失旧目录路径的重命名仍触发重建，以免索引保留移动前的条目。日志使用文件引用号，无需输出目录或文件名。

## Verification

- `internal/platform/usn_test.go::TestUSNReduceReportsFirstUnresolvedRecord`
- `internal/platform/usn_test.go::TestUSNCoalescedRenameUsesLatestSpelling`

Proved: 修复前测试预期看到首条失败记录的 USN 和引用号，实际只收到 `UnresolvedFRN`，见 `docs/agent-notes-evidence/2026-11-29-usn-fallback-detail-red.log`。修复后 `go test -race ./internal/platform ./internal/core -run 'USN|DiskIndexHardLink' -count=1` 通过。

Proved: 2026-12-02 修复前，合并后的 `File -> file -> File` 连续仅改大小写重命名丢掉最新拼写并输出 `C:\file`，见 `docs/agent-notes-evidence/2026-12-02-fortnight-index-update-red.log`；按 `rec.USN` 降序去重后通过。
