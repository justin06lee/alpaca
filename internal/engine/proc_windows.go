//go:build windows

package engine

import "os"

// terminate stops the process. Windows has no polite signal a console
// program without a console can receive.
func terminate(p *os.Process) { _ = p.Kill() }
