//go:build !linux

package searxng

import "os/exec"

// setProcAttrs does nothing here: SearXNG stays in alpaca's process group,
// so a terminal closing or a ctrl-c reaches it too.
func setProcAttrs(cmd *exec.Cmd) {}
