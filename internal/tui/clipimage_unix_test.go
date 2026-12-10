//go:build unix

package tui

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A launched opener has to be reaped once it exits. Signal 0 still reaches a
// zombie, so it only starts failing with ESRCH when the process is truly
// gone from the table — which, without the Wait, was never.
func TestOpenerIsReapedAfterItExits(t *testing.T) {
	cmd := exec.Command("true")
	if err := startAndReap(cmd); err != nil {
		t.Fatalf("startAndReap: %v", err)
	}
	pid := cmd.Process.Pid

	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still in the process table: it exited and was never reaped", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
