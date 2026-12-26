//go:build linux

// This file restarts the Falco process from inside itself: after a graceful
// shutdown requested from the web UI, the process replaces its own image with
// a fresh copy of the same binary, re-running startup (which applies any
// staged restore) with the same arguments and environment.
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// restartExitCode is the status the process exits with when a restart was
// requested but it could not re-exec itself, so an external supervisor (a
// systemd user unit or a wrapper script) knows to start it again.
const restartExitCode = 75

// errRestartExit marks a requested restart that could not re-exec; main exits
// with restartExitCode for it.
var errRestartExit = errors.New("restart requested but self re-exec failed")

// restartSelf replaces the running process with a fresh copy of itself. It
// returns only when the re-exec fails; on success the new image runs main
// from the start.
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("%w: %v", errRestartExit, err)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		return fmt.Errorf("%w: %v", errRestartExit, err)
	}
	return nil // unreachable: a successful Exec does not return
}
