//go:build !windows && !darwin

package platform

import (
	"os/exec"
	"sync"
	"syscall"
)

func startCommandTree(cmd *exec.Cmd) (*startedCommandTree, error) {
	return startExecCommandTree(cmd)
}

func startExecCommandTree(cmd *exec.Cmd) (*startedCommandTree, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var once sync.Once
	return &startedCommandTree{
		kill: func() { once.Do(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }) },
		wait: func() (*int, bool, error) { return waitExecCommand(cmd) },
	}, nil
}
