//go:build !linux

package engine

import "os/exec"

// setProcAttrs does nothing here. llama-server stays in alpaca's process
// group, so a terminal closing or a ctrl-c reaches it too.
func setProcAttrs(cmd *exec.Cmd) {}
