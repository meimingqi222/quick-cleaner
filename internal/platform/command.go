package platform

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"time"
)

// ProcessResult distinguishes normal nonzero exits from transport failures and signals.
type ProcessResult struct {
	Stdout, Stderr []byte
	ExitCode       *int
	OK             bool
}

type startedCommandTree struct {
	kill func()
	wait func() (exitCode *int, ok bool, err error)
}

func waitExecCommand(cmd *exec.Cmd) (*int, bool, error) {
	err := cmd.Wait()
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return nil, false, err
		}
	}
	if cmd.ProcessState == nil {
		return nil, false, nil
	}
	var exitCode *int
	if code := cmd.ProcessState.ExitCode(); code != -1 {
		exitCode = &code
	}
	return exitCode, cmd.ProcessState.Success(), nil
}

// RunCommandTree owns cmd's output streams. The deadline includes descendant-held
// pipes, not just the direct child's lifetime. A command must not already be started.
func RunCommandTree(cmd *exec.Cmd, timeout time.Duration) (ProcessResult, bool) {
	return RunCommandTreeContext(context.Background(), cmd, timeout)
}

// Cancellation remains active until both pipes close, including when the direct
// child has exited but descendants still own its output streams.
func RunCommandTreeContext(ctx context.Context, cmd *exec.Cmd, timeout time.Duration) (ProcessResult, bool) {
	if cmd == nil || timeout <= 0 || cmd.Process != nil || ctx.Err() != nil {
		return ProcessResult{}, false
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := bounded.Deadline()
	outR, outW, err := os.Pipe()
	if err != nil {
		return ProcessResult{}, false
	}
	defer outR.Close()
	defer outW.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		return ProcessResult{}, false
	}
	defer errR.Close()
	defer errW.Close()
	cmd.Stdout, cmd.Stderr = outW, errW
	started, err := startCommandTree(cmd)
	if err != nil {
		return ProcessResult{}, false
	}
	defer started.kill()
	outW.Close()
	errW.Close()
	var out, stderr bytes.Buffer
	reads := make(chan error, 2)
	go func() { _, e := io.Copy(&out, outR); reads <- e }()
	go func() { _, e := io.Copy(&stderr, errR); reads <- e }()
	type waitOutcome struct {
		exitCode *int
		ok       bool
		err      error
	}
	wait := make(chan waitOutcome, 1)
	go func() {
		code, ok, e := started.wait()
		wait <- waitOutcome{exitCode: code, ok: ok, err: e}
	}()
	var outcome waitOutcome
	finished, count, valid := false, 0, true
	for !finished || count < 2 {
		select {
		case outcome = <-wait:
			finished = true
			if outcome.err != nil {
				valid = false
			}
		case e := <-reads:
			count++
			if e != nil {
				valid = false
			}
		case <-bounded.Done():
			started.kill()
			outR.Close()
			errR.Close()
			if !finished {
				<-wait
			}
			for count < 2 {
				<-reads
				count++
			}
			return ProcessResult{}, false
		}
	}
	if !valid || bounded.Err() != nil || !time.Now().Before(deadline) {
		return ProcessResult{}, false
	}
	return ProcessResult{
		Stdout:   out.Bytes(),
		Stderr:   stderr.Bytes(),
		ExitCode: outcome.exitCode,
		OK:       outcome.ok,
	}, true
}
