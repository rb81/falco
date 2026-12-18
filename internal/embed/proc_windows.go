// This file is the same as proc_unix.go for systems without process groups: it
// can only end the child itself.

//go:build windows

package embed

import "os/exec"

// setGroup does nothing on this system.
func setGroup(*exec.Cmd) {}

// killGroup ends the child.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// lowerPriority does nothing on this system.
func lowerPriority(*exec.Cmd) {}
