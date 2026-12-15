//go:build !windows && !unix

package platform

func InstanceRunning() bool     { return false }
func AcquireInstance() bool     { return true }
func WakeRunningInstance() bool { return false }
func OnInstanceWake(func())     {}
func ReleaseInstance()          {}
