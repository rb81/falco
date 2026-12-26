//go:build !linux

// This file stubs the self restart off-Linux: the process cannot re-exec
// itself there, so a requested restart exits with the restart code and the
// web UI tells the owner to start Falco the way they usually do.
package main

import "errors"

// restartExitCode is the status the process exits with when a restart was
// requested but it could not re-exec itself, so an external supervisor (a
// systemd user unit or a wrapper script) knows to start it again.
const restartExitCode = 75

// errRestartExit marks a requested restart that could not re-exec; main exits
// with restartExitCode for it.
var errRestartExit = errors.New("restart requested but self re-exec is unavailable on this platform")

// restartSelf always fails off-Linux; see restart_linux.go for the real
// implementation.
func restartSelf() error { return errRestartExit }
