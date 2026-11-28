package core

import "strings"

// Downloading, verifying and replacing the app belong to mygo.Updater; these
// types only describe the update state the UI shows.
const (
	FirstCheckDelayMS uint64 = 10_000
	CheckIntervalMS   uint64 = 4 * 60 * 60 * 1000
)

type DownloadProgress struct {
	Percent     float32
	Transferred uint64
	Total       *uint64
}

type UpdateOperation uint8

const (
	UpdateCheck UpdateOperation = iota
	UpdateDownload
	UpdateInstall
)

type UpdateStatusKind uint8

const (
	UpdateIdle UpdateStatusKind = iota
	UpdateChecking
	UpdateNotAvailable
	UpdateAvailable
	UpdateDownloading
	UpdateDownloaded
	UpdateInstalling
	UpdateError
)

// Only fields belonging to Kind are meaningful.
type UpdateStatus struct {
	Kind           UpdateStatusKind
	CurrentVersion string
	LatestVersion  string
	ReleaseURL     string
	Notes          string
	Progress       DownloadProgress
	Operation      UpdateOperation
	Message        string
}

func (s UpdateStatus) LatestVersionValue() *string {
	switch s.Kind {
	case UpdateAvailable, UpdateDownloading, UpdateDownloaded, UpdateInstalling:
		v := s.LatestVersion
		return &v
	}
	return nil
}

func (s UpdateStatus) WantsAttention() bool {
	switch s.Kind {
	case UpdateAvailable, UpdateDownloading, UpdateDownloaded, UpdateInstalling, UpdateError:
		return true
	}
	return false
}

func NormalizeVersion(v string) string { return strings.TrimLeft(strings.TrimSpace(v), "vV") }

func IsSkipped(latest string, skipped *string) bool {
	return skipped != nil && NormalizeVersion(latest) == NormalizeVersion(*skipped)
}
