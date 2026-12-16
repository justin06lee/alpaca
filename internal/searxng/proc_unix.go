//go:build unix

package searxng

import (
	"os/exec"
	"syscall"
)

// stopProcess asks SearXNG to exit.
func stopProcess(cmd *exec.Cmd) { _ = cmd.Process.Signal(syscall.SIGTERM) }
