//go:build linux

package engine

import (
	"os/exec"
	"syscall"
)

// setProcAttrs has the kernel stop llama-server if alpaca dies without
// cleaning up, so a crashed alpaca does not leave gigabytes of model loaded.
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
