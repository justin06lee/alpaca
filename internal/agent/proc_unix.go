//go:build unix

package agent

import (
	"os/exec"
	"syscall"
)

// shell runs a command line the way a terminal would.
func shell(command string) *exec.Cmd { return exec.Command("/bin/sh", "-c", command) }

// ownGroup puts the command in a process group of its own, so stopping it
// stops the whole group: a test runner's children, a server it started.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// stop kills the command's process group.
func stop(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
