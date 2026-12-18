//go:build !darwin && !linux

package main

// machineMemory is this machine's RAM in bytes, or 0 when it cannot tell.
func machineMemory() int64 { return 0 }
