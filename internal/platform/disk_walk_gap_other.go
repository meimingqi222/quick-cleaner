//go:build !darwin && !linux

package platform

func MacWalkGapRetryable(path string) bool { return false }

func MacWalkGapGone(path string) bool { return false }
