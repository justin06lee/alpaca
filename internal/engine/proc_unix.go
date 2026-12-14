//go:build unix

package engine

import (
	"os"
	"syscall"
)

// terminate asks the process to exit cleanly.
func terminate(p *os.Process) { _ = p.Signal(syscall.SIGTERM) }
