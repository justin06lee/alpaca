//go:build windows

package searxng

import "os/exec"

// stopProcess ends SearXNG; Windows has no polite signal for it.
func stopProcess(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
