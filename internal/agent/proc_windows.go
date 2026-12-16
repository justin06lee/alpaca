//go:build windows

package agent

import "os/exec"

// shell runs a command line the way a terminal would.
func shell(command string) *exec.Cmd { return exec.Command("cmd", "/C", command) }

// ownGroup leaves the default: stopping the command kills the process.
func ownGroup(cmd *exec.Cmd) {}

// stop kills the command.
func stop(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
