//go:build linux

package searxng

import (
	"os/exec"
	"syscall"
)

// setProcAttrs has the kernel stop SearXNG if alpaca dies without cleaning
// up.
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
