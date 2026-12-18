// This file starts the engine in its own process group and ends the whole group,
// so no helper process outlives it.

//go:build !windows

package embed

import (
	"os/exec"
	"syscall"
)

// setGroup puts the child in a new process group.
func setGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killGroup ends the child and anything it started.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// lowerPriority makes the started child run at a politer scheduling priority.
// It is best effort: if the system refuses, the engine just runs normally.
func lowerPriority(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, enginePriority)
	}
}
