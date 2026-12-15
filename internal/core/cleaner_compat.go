package core

import (
	"os"
	"strings"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
)

type (
	Disposal       = cleaner.Disposal
	CleanResult    = cleaner.CleanResult
	FailReason     = cleaner.FailReason
	CleanFailure   = cleaner.CleanFailure
	CleanSnapshot  = cleaner.CleanSnapshot
	CleanProgress  = cleaner.CleanProgress
	TargetFailInfo = cleaner.TargetFailInfo
	RemainingLive  = cleaner.RemainingLive
	TargetIdentity = cleaner.TargetIdentity
	SpotCheck      = cleaner.SpotCheck
)

const (
	Permanent  Disposal = cleaner.Permanent
	RecycleBin Disposal = cleaner.RecycleBin

	CleanOK           CleanResult = cleaner.CleanOK
	CleanSkipped      CleanResult = cleaner.CleanSkipped
	CleanFailed       CleanResult = cleaner.CleanFailed
	CleanManualAction CleanResult = cleaner.CleanManualAction

	FailInUse              FailReason = cleaner.FailInUse
	FailAccessDenied       FailReason = cleaner.FailAccessDenied
	FailUnverified         FailReason = cleaner.FailUnverified
	FailChanged            FailReason = cleaner.FailChanged
	FailWorktreeDirty      FailReason = cleaner.FailWorktreeDirty
	FailWorktreeLocked     FailReason = cleaner.FailWorktreeLocked
	FailWorktreeUnverified FailReason = cleaner.FailWorktreeUnverified
	FailWorktreeManaged    FailReason = cleaner.FailWorktreeManaged
	FailOther              FailReason = cleaner.FailOther

	SpotClear   SpotCheck = cleaner.SpotClear
	SpotBusy    SpotCheck = cleaner.SpotBusy
	SpotUnknown SpotCheck = cleaner.SpotUnknown
)

func AddWhitelist(path string) ([]string, bool) { return cleaner.AddWhitelist(path) }
func AtOrUnder(s, base string) bool             { return cleaner.AtOrUnder(s, base) }
func CaptureIdentity(path string) (TargetIdentity, bool) {
	return cleaner.CaptureIdentity(path)
}
func CleanPath(path string, p *CleanProgress) CleanResult { return cleaner.CleanPath(path, p) }
func CurrentWhitelist() []string                          { return cleaner.CurrentWhitelist() }
func DeleteTree(path string, p *CleanProgress) CleanResult {
	return cleaner.DeleteTree(path, p)
}
func Dispose(path string, disposal Disposal, p *CleanProgress) CleanResult {
	return cleaner.Dispose(path, disposal, p)
}
func HasWhitelistEntryUnder(path string) bool { return cleaner.HasWhitelistEntryUnder(path) }
func HoldsLiveDatabase(path string) bool      { return cleaner.HoldsLiveDatabase(path) }
func IdentityFromMetadata(info os.FileInfo) (TargetIdentity, bool) {
	return cleaner.IdentityFromMetadata(info)
}
func IsContentsProtected(path string) bool { return cleaner.IsContentsProtected(path) }
func IsDevelopmentInstallationPath(path string) bool {
	return cleaner.IsDevelopmentInstallationPath(path)
}
func IsElevatedResidualTarget(path string) bool { return cleaner.IsElevatedResidualTarget(path) }
func IsLiveDatabase(path string) bool           { return cleaner.IsLiveDatabase(path) }
func IsManagedAgentWorktree(path string) bool   { return cleaner.IsManagedAgentWorktree(path) }
func IsNTFSMetaName(name string) bool           { return cleaner.IsNTFSMetaName(name) }
func IsOpen(path string) (bool, bool)           { return cleaner.IsOpen(path) }
func IsProtected(path string) bool              { return cleaner.IsProtected(path) }
func IsProtectedResidualPath(path string) bool  { return cleaner.IsProtectedResidualPath(path) }
func IsSQLiteCompanionName(name string) bool    { return cleaner.IsSQLiteCompanionName(name) }
func IsSystemManagedLocation(path string) bool  { return cleaner.IsSystemManagedLocation(path) }
func IsSystemRootDir(path string) bool          { return cleaner.IsSystemRootDir(path) }
func IsWhitelisted(path string) bool            { return cleaner.IsWhitelisted(path) }
func NewCleanProgress(files, bytes uint64) *CleanProgress {
	return cleaner.NewCleanProgress(files, bytes)
}
func Norm(s string) string                         { return cleaner.Norm(s) }
func ReloadWhitelist(raw []string) bool            { return cleaner.ReloadWhitelist(raw) }
func RemoveWhitelist(path string) ([]string, bool) { return cleaner.RemoveWhitelist(path) }
func RootIdentityHolds(path string, identity *TargetIdentity) bool {
	return cleaner.RootIdentityHolds(path, identity)
}
func SQLiteFamilyKey(name string) (string, bool) { return cleaner.SQLiteFamilyKey(name) }
func SpotCheckInUse(paths []string) map[string]SpotCheck {
	return cleaner.SpotCheckInUse(paths)
}
func UnderHomeAppSupport(path string) bool { return cleaner.UnderHomeAppSupport(path) }

func CleanDirContents(dir string, p *CleanProgress) CleanReport {
	var report CleanReport
	cleaner.CleanDirContents(dir, p, report.RecordTarget)
	return report
}

func EmptyTrash(p *CleanProgress) CleanReport {
	var report CleanReport
	cleaner.EmptyTrash(p, report.RecordTarget)
	return report
}

func ruleEvidenceLink(md os.FileInfo) bool { return cleaner.IsLink(md) }
func captureIdentityUsing(path string, lstat func(string) (os.FileInfo, error)) (TargetIdentity, bool) {
	return cleaner.CaptureIdentityUsing(path, lstat)
}
func developmentInstallationLexical(path string) bool {
	return cleaner.DevelopmentInstallationLexical(path)
}
func developmentInstallationAncestors(path string, stat func(string) (os.FileInfo, error)) bool {
	return cleaner.DevelopmentInstallationAncestors(path, stat)
}
func liveDatabaseWithProbe(path string, probe func(string) (bool, bool), requireStale bool) bool {
	return cleaner.LiveDatabaseWithProbe(path, probe, requireStale)
}
func cleanPathProbing(path string, p *CleanProgress, liveDB func(string) bool) CleanResult {
	return cleaner.CleanPathProbing(path, p, liveDB)
}
func recyclePathProbing(path string, p *CleanProgress, move func(string) error, liveDB func(string) bool) CleanResult {
	return cleaner.RecyclePathProbing(path, p, move, liveDB)
}
func recyclePathWith(path string, p *CleanProgress, move func(string) error) CleanResult {
	return cleaner.RecyclePathWith(path, p, move)
}
func residualDisposeRelaxed(path string, disposal Disposal, p *CleanProgress) CleanResult {
	return cleaner.ResidualDisposeRelaxed(path, disposal, p)
}
func cleanFile(path string, size uint64, p *CleanProgress) CleanResult {
	return cleaner.CleanFile(path, size, p)
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func atOrUnder(s, base string) bool { return cleaner.AtOrUnder(s, base) }

func member(s string, list []string) bool {
	for _, v := range list {
		if s == v {
			return true
		}
	}
	return false
}
