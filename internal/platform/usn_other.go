//go:build !windows

package platform

import "context"

// QueryUSNJournal is only supported on Windows NTFS volumes.
func QueryUSNJournal(volume VolumeID) (USNJournalInfo, error) {
	return USNJournalInfo{}, ErrUSNUnavailable
}

// ReadUSNChanges is only supported on Windows NTFS volumes.
func ReadUSNChanges(ctx context.Context, volume VolumeID, sinceJournalID uint64, sinceUSN int64, cacheDir string) (*USNChanges, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, ErrUSNUnavailable
}
